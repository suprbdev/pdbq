package e2e

import (
	"strings"
	"testing"

	"github.com/suprbdev/pdbq/internal/config"
)

const calendarSchemaSQL = `
DROP SCHEMA IF EXISTS calendar_e2e CASCADE;
CREATE SCHEMA calendar_e2e;
SET search_path TO calendar_e2e;
CREATE DOMAIN day AS date;
CREATE TABLE visit (id int PRIMARY KEY, visited_on date, local_at timestamp, seen_at timestamptz, billed_on day, noted_on date);
CREATE INDEX ON visit (visited_on); CREATE INDEX ON visit (local_at); CREATE INDEX ON visit (seen_at); CREATE INDEX ON visit (billed_on);
INSERT INTO visit VALUES
	(1, '2025-12-29', '2025-12-29 09:15', '2025-12-31 23:30+00', '2026-01-31', '2026-01-01'),
	(2, '2026-01-04', '2026-01-04 10:00', '2026-01-01 00:30+00', '2026-02-01', '2026-01-01'),
	(3, '2026-01-05', '2026-01-05 23:59:59.9', '2026-01-04 16:00+00', NULL, NULL),
	(4, '2026-02-10', '2026-02-10 10:30', NULL, NULL, NULL),
	(5, '2026-04-01', '2026-04-01 02:00', NULL, NULL, NULL),
	(6, '2024-02-29', '2024-02-29 00:00', NULL, NULL, NULL),
	(7, NULL, NULL, NULL, NULL, NULL),
	(8, 'infinity', 'infinity', NULL, NULL, NULL);
CREATE VIEW visit_log AS SELECT id, visited_on, local_at FROM visit;
RESET search_path;
`

// calendarServer serves the calendar_e2e schema with aggregates enabled, the
// X-Timezone header setting the session time zone and the visited_on column
// of the visit_log view orderable.
func calendarServer(t *testing.T, mutate func(*config.Config)) string {
	t.Helper()
	execAll(t, testConn(t), calendarSchemaSQL)
	t.Cleanup(func() { execAll(t, testConn(t), `DROP SCHEMA IF EXISTS calendar_e2e CASCADE`) })
	return testServer(t, func(c *config.Config) {
		c.Schema.Schemas = []string{"calendar_e2e"}
		c.Aggregates.Enabled = true
		c.RequestSettings.Headers = map[string]string{"x-timezone": "timezone"}
		c.Filters.AllowColumns = map[string][]string{"calendar_e2e.visit_log": {"visited_on"}}
		if mutate != nil {
			mutate(c)
		}
	}).URL
}

// TestCalendarGroupings checks the keys and counts of the groupBy values
// derived from date and timestamp columns: periods and parts of the date in
// calendar order, dates as dates, and timestamptz in the session time zone.
func TestCalendarGroupings(t *testing.T) {
	url := calendarServer(t, nil)
	for _, tc := range []struct{ name, zone, args, group, want string }{
		{"date week", "UTC", `(filter: {id: {lessThan: 8}})`, `groupBy: [VISITED_ON_TRUNCATED_TO_WEEK]`,
			`[["2024-02-26"], "1", ["2025-12-29"], "2", ["2026-01-05"], "1", ["2026-02-09"], "1", ["2026-03-30"], "1", [null], "1"]`},
		{"date month", "UTC", `(filter: {id: {lessThan: 8}})`, `groupBy: [VISITED_ON_TRUNCATED_TO_MONTH]`,
			`[["2024-02-01"], "1", ["2025-12-01"], "1", ["2026-01-01"], "2", ["2026-02-01"], "1", ["2026-04-01"], "1", [null], "1"]`},
		{"date quarter", "UTC", `(filter: {id: {lessThan: 8}})`, `groupBy: [VISITED_ON_TRUNCATED_TO_QUARTER]`,
			`[["2024-01-01"], "1", ["2025-10-01"], "1", ["2026-01-01"], "3", ["2026-04-01"], "1", [null], "1"]`},
		{"date year", "UTC", `(filter: {id: {lessThan: 8}})`, `groupBy: [VISITED_ON_TRUNCATED_TO_YEAR]`,
			`[["2024-01-01"], "1", ["2025-01-01"], "1", ["2026-01-01"], "4", [null], "1"]`},
		{"date in another zone", "America/Los_Angeles", `(filter: {id: {lessThan: 4}})`, `groupBy: [VISITED_ON_TRUNCATED_TO_MONTH, VISITED_ON_DAY_OF_WEEK]`,
			`[["2025-12-01", "1"], "1", ["2026-01-01", "1"], "1", ["2026-01-01", "7"], "1"]`},
		{"day of week", "UTC", `(filter: {id: {lessThan: 8}})`, `groupBy: [VISITED_ON_DAY_OF_WEEK]`,
			`[["1"], "2", ["2"], "1", ["3"], "1", ["4"], "1", ["7"], "1", [null], "1"]`},
		{"timestamp day of week", "Asia/Tokyo", `(filter: {id: {lessThan: 8}})`, `groupBy: [LOCAL_AT_DAY_OF_WEEK]`,
			`[["1"], "2", ["2"], "1", ["3"], "1", ["4"], "1", ["7"], "1", [null], "1"]`},
		{"hours sort as numbers", "Asia/Tokyo", `(filter: {id: {lessThan: 8}})`, `groupBy: [LOCAL_AT_HOUR_OF_DAY]`,
			`[["0"], "1", ["2"], "1", ["9"], "1", ["10"], "2", ["23"], "1", [null], "1"]`},
		{"timestamp week and year", "Asia/Tokyo", `(filter: {id: {lessThan: 4}})`, `groupBy: [LOCAL_AT_TRUNCATED_TO_WEEK, LOCAL_AT_TRUNCATED_TO_YEAR]`,
			`[["2025-12-29T00:00:00", "2025-01-01T00:00:00"], "1", ["2025-12-29T00:00:00", "2026-01-01T00:00:00"], "1", ["2026-01-05T00:00:00", "2026-01-01T00:00:00"], "1"]`},
		{"timestamptz month in UTC", "UTC", `(filter: {id: {lessThan: 4}})`, `groupBy: [SEEN_AT_TRUNCATED_TO_MONTH]`,
			`[["2025-12-01T00:00:00+00:00"], "1", ["2026-01-01T00:00:00+00:00"], "2"]`},
		{"timestamptz month in Tokyo", "Asia/Tokyo", `(filter: {id: {lessThan: 4}})`, `groupBy: [SEEN_AT_TRUNCATED_TO_MONTH]`,
			`[["2026-01-01T00:00:00+09:00"], "3"]`},
		{"timestamptz week in Tokyo", "Asia/Tokyo", `(filter: {id: {lessThan: 4}})`, `groupBy: [SEEN_AT_TRUNCATED_TO_WEEK]`,
			`[["2025-12-29T00:00:00+09:00"], "2", ["2026-01-05T00:00:00+09:00"], "1"]`},
		{"timestamptz parts in UTC", "UTC", `(filter: {id: {lessThan: 4}})`, `groupBy: [SEEN_AT_DAY_OF_WEEK, SEEN_AT_HOUR_OF_DAY]`,
			`[["3", "23"], "1", ["4", "0"], "1", ["7", "16"], "1"]`},
		{"timestamptz parts in Tokyo", "Asia/Tokyo", `(filter: {id: {lessThan: 4}})`, `groupBy: [SEEN_AT_DAY_OF_WEEK, SEEN_AT_HOUR_OF_DAY]`,
			`[["1", "1"], "1", ["4", "8"], "1", ["4", "9"], "1"]`},
		{"domain over date", "UTC", `(filter: {id: {lessThan: 3}})`, `groupBy: [BILLED_ON_TRUNCATED_TO_MONTH, BILLED_ON_DAY_OF_WEEK]`,
			`[["2026-01-01", "6"], "1", ["2026-02-01", "7"], "1"]`},
		{"infinity", "UTC", `(filter: {id: {equalTo: 8}})`, `groupBy: [VISITED_ON_TRUNCATED_TO_WEEK, LOCAL_AT_TRUNCATED_TO_YEAR, VISITED_ON_DAY_OF_WEEK, LOCAL_AT_HOUR_OF_DAY]`,
			`[["infinity", "infinity", null, null], "1"]`},
		{"having", "UTC", ``, `groupBy: [VISITED_ON_TRUNCATED_TO_YEAR], having: {distinctCount: {id: {greaterThan: "1"}}, max: {id: {lessThan: 8}}}`,
			`[["2026-01-01"], "4"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := postRaw(t, url, `{ allVisits`+tc.args+` { groupedAggregates(`+tc.group+`) { keys count } } }`, map[string]string{"X-Timezone": tc.zone})
			if got, want := groupPairs(t, raw, "allVisits"), normalizeStr(t, tc.want); got != want {
				t.Errorf("got %s, want %s", got, want)
			}
		})
	}

	t.Run("view", func(t *testing.T) {
		raw := postRaw(t, url, `{ allVisitLogs(filter: {visitedOn: {lessThan: "2026-01-05"}}) { groupedAggregates(groupBy: [VISITED_ON_TRUNCATED_TO_YEAR]) { keys count } } }`, nil)
		if got, want := groupPairs(t, raw, "allVisitLogs"), normalizeStr(t, `[["2024-01-01"], "1", ["2025-01-01"], "1", ["2026-01-01"], "1"]`); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	})
	t.Run("zone in the connection string", func(t *testing.T) {
		url := calendarServer(t, func(c *config.Config) {
			sep := "?"
			if strings.Contains(c.Database.URL, "?") {
				sep = "&"
			}
			c.Database.URL += sep + "timezone=Asia/Tokyo"
		})
		raw := postRaw(t, url, `{ allVisits(filter: {id: {lessThan: 4}}) { groupedAggregates(groupBy: [SEEN_AT_TRUNCATED_TO_YEAR]) { keys count } } }`, nil)
		if got, want := groupPairs(t, raw, "allVisits"), normalizeStr(t, `[["2026-01-01T00:00:00+09:00"], "3"]`); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	})
	t.Run("only orderable columns", func(t *testing.T) {
		sdl := getSDL(t, url)
		for _, name := range []string{"NOTED_ON_TRUNCATED_TO_MONTH", "NOTED_ON_DAY_OF_WEEK"} {
			if strings.Contains(sdl, name) {
				t.Errorf("%s of a column without an index", name)
			}
		}
	})
	t.Run("simple names", func(t *testing.T) {
		url := calendarServer(t, func(c *config.Config) { c.Plugins.Settings.SimpleNames.Enabled = true })
		raw := postRaw(t, url, `{ visits(filter: {id: {lessThan: 3}}) { groupedAggregates(groupBy: [VISITED_ON_TRUNCATED_TO_MONTH]) { keys count } } }`, nil)
		if got, want := groupPairs(t, raw, "visits"), normalizeStr(t, `[["2025-12-01"], "1", ["2026-01-01"], "1"]`); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	})
}

// groupPairs flattens the groupedAggregates of field in a response into a JSON
// list of each group's keys and count in turn.
func groupPairs(t *testing.T, raw, field string) string {
	t.Helper()
	var res gqlResp
	mustUnmarshal(t, []byte(raw), &res)
	requireNoErrors(t, res)
	groups, _ := dig(t, decode(t, res.Data[field]), "groupedAggregates").([]any)
	pairs := []any{}
	for _, g := range groups {
		pairs = append(pairs, dig(t, g, "keys"), dig(t, g, "count"))
	}
	return string(mustJSON(t, pairs))
}

// TestCalendarGroupingsContract checks that a contract hiding a date column
// has none of the values derived from it.
func TestCalendarGroupingsContract(t *testing.T) {
	_, base := contractsServerWith(t, false, func(c *config.Config) { c.Aggregates.Enabled = true },
		`ALTER TABLE `+contractsSchema+`.customers ADD COLUMN joined_on date`,
		`COMMENT ON COLUMN `+contractsSchema+`.customers.joined_on IS '@behavior -contract:public'`)
	if !strings.Contains(getSDL(t, base), "JOINED_ON_TRUNCATED_TO_MONTH") {
		t.Error("the full schema lacks JOINED_ON_TRUNCATED_TO_MONTH")
	}
	if strings.Contains(getSDL(t, base+"/public"), "JOINED_ON") {
		t.Error("the public contract mentions the hidden joined_on column")
	}
}
