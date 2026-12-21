package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/suprbdev/pdbq/internal/config"
)

const parallelSchemaSQL = `
DROP SCHEMA IF EXISTS par CASCADE;
CREATE SCHEMA par;
SET search_path TO par;
CREATE TABLE cell (id int PRIMARY KEY, n int NOT NULL, owner text NOT NULL);
INSERT INTO cell VALUES (1, 0, 'anonymous'), (2, 0, 'app_user');
CREATE SEQUENCE flaky_seq;
CREATE FUNCTION slow_value(n int) RETURNS int STABLE LANGUAGE plpgsql AS
	$$ BEGIN PERFORM pg_sleep(0.2); RETURN n; END $$;
CREATE FUNCTION slow_who(n int) RETURNS text STABLE LANGUAGE plpgsql AS
	$$ BEGIN PERFORM pg_sleep(0.05); RETURN concat_ws('|', n, current_user, current_setting('app.locale', true)); END $$;
CREATE FUNCTION slow_fail(n int) RETURNS int STABLE LANGUAGE plpgsql AS
	$$ BEGIN PERFORM pg_sleep(0.05); RAISE EXCEPTION 'failure %', n USING ERRCODE = '22012'; END $$;
CREATE FUNCTION cell_after(seconds float8) RETURNS int STABLE LANGUAGE plpgsql AS
	$$ BEGIN PERFORM pg_sleep(seconds); RETURN (SELECT n FROM par.cell WHERE id = 1); END $$;
CREATE FUNCTION pid(n int) RETURNS int STABLE LANGUAGE plpgsql AS
	$$ BEGIN PERFORM pg_sleep(0.05); RETURN pg_backend_pid(); END $$;
CREATE FUNCTION flaky() RETURNS int STABLE LANGUAGE plpgsql AS $$ BEGIN
	IF nextval('par.flaky_seq') = 1 THEN RAISE EXCEPTION 'flaky' USING ERRCODE = '40001'; END IF;
	RETURN 1; END $$;
ALTER TABLE cell ENABLE ROW LEVEL SECURITY;
CREATE POLICY own ON cell FOR SELECT USING (owner = current_user);
GRANT USAGE ON SCHEMA par TO anonymous, app_user;
GRANT SELECT ON cell TO anonymous, app_user;
GRANT USAGE ON SEQUENCE flaky_seq TO anonymous, app_user;
RESET search_path;
`

// parallelServer serves the par schema with transactions.parallel_fields.
func parallelServer(t *testing.T, fields int, mutate func(*config.Config)) string {
	t.Helper()
	conn := testConn(t)
	execAll(t, conn, parallelSchemaSQL)
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), `DROP SCHEMA IF EXISTS par CASCADE`) })
	return testServer(t, func(c *config.Config) {
		c.Schema.Schemas = []string{"par"}
		c.TX.ParallelFields = fields
		if mutate != nil {
			mutate(c)
		}
	}).URL
}

const fourSlow = `{ a: slowValue(n: 1) b: slowValue(n: 2) c: slowValue(n: 3) d: slowValue(n: 4) }`

func TestParallelFieldsLatency(t *testing.T) {
	for _, tc := range []struct {
		name     string
		fields   int
		mutate   func(*config.Config)
		min, max time.Duration
	}{
		{"off", 1, nil, 800 * time.Millisecond, 0},
		{"read committed", 4, nil, 0, 600 * time.Millisecond},
		{"with identity", 4, headersIdentity, 0, 600 * time.Millisecond},
		{"repeatable read", 4, func(c *config.Config) { c.TX.Isolation = "repeatable_read" }, 0, 600 * time.Millisecond},
		{"two at a time", 2, nil, 400 * time.Millisecond, 700 * time.Millisecond},
		{"serializable", 4, func(c *config.Config) { c.TX.Isolation = "serializable" }, 800 * time.Millisecond, 0},
		{"per request", 4, func(c *config.Config) { c.TX.PerRequest = true }, 800 * time.Millisecond, 0},
		{"one connection", 4, func(c *config.Config) { c.Database.MaxConns = 1 }, 800 * time.Millisecond, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url := parallelServer(t, tc.fields, tc.mutate)
			postRaw(t, url, fourSlow, nil)
			start := time.Now()
			got := postRaw(t, url, fourSlow, nil)
			took := time.Since(start)
			if want := `{"data":{"a":1,"b":2,"c":3,"d":4}}`; got != want {
				t.Errorf("got %s", got)
			}
			if took < tc.min || tc.max > 0 && took > tc.max {
				t.Errorf("took %s, want %s to %s", took, tc.min, tc.max)
			}
		})
	}
}

// TestParallelFieldsSmallPool: many operations wanting more connections than
// the pool has all complete.
func TestParallelFieldsSmallPool(t *testing.T) {
	for _, iso := range []string{"read_committed", "repeatable_read"} {
		t.Run(iso, func(t *testing.T) {
			url := parallelServer(t, 4, func(c *config.Config) {
				c.Database.MaxConns = 2
				c.TX.Isolation = iso
			})
			var wg sync.WaitGroup
			for range 25 {
				wg.Go(func() {
					for i := range 8 {
						q := fmt.Sprintf(`{ a: allCells { totalCount } b: allCells { totalCount } c: cellAfter(seconds: %g) d: allCells { totalCount } }`, float64(i%3)/500)
						if got := postRaw(t, url, q, nil); !strings.HasPrefix(got, `{"data"`) {
							t.Errorf("got %s", got)
						}
					}
				})
			}
			wg.Wait()
		})
	}
}

// TestParallelFieldsIdentity: every field runs as the request's role, with
// its settings, on more than one connection.
func TestParallelFieldsIdentity(t *testing.T) {
	for _, iso := range []string{"read_committed", "repeatable_read"} {
		t.Run(iso, func(t *testing.T) {
			url := parallelServer(t, 4, func(c *config.Config) {
				headersIdentity(c)
				c.TX.Isolation = iso
				c.RequestSettings.Headers = map[string]string{"x-locale": "app.locale"}
			})
			q := `{ a: slowWho(n: 1) t: __typename b: slowWho(n: 2) c: slowWho(n: 3) d: slowWho(n: 4) x: allCells { nodes { id } } y: allCells { nodes { id } } }`
			for role, id := range map[string]int{"anonymous": 1, "app_user": 2} {
				headers := map[string]string{"X-Locale": "ja"}
				if role != "anonymous" {
					headers["X-Pdbq-Claim-Role"] = role
				}
				cells := fmt.Sprintf(`{"nodes":[{"id":%d}]}`, id)
				want := fmt.Sprintf(`{"data":{"a":"1|%[1]s|ja","t":"Query","b":"2|%[1]s|ja","c":"3|%[1]s|ja","d":"4|%[1]s|ja","x":%[2]s,"y":%[2]s}}`, role, cells)
				if got := postRaw(t, url, q, headers); got != want {
					t.Errorf("got  %s\nwant %s", got, want)
				}
			}
			var out struct{ Data map[string]int }
			got := postRaw(t, url, `{ a: pid(n: 1) b: pid(n: 2) c: pid(n: 3) }`, nil)
			if err := json.Unmarshal([]byte(got), &out); err != nil {
				t.Fatal(err)
			}
			if out.Data["a"] == out.Data["b"] && out.Data["b"] == out.Data["c"] {
				t.Errorf("fields shared one connection: %s", got)
			}
		})
	}
}

// TestParallelFieldsSnapshot: at repeatable read, set in the configuration
// or as the server's default, fields running on different connections read
// the same version of a row that another session keeps updating.
func TestParallelFieldsSnapshot(t *testing.T) {
	for name, mutate := range map[string]func(*config.Config){
		"configured": func(c *config.Config) { c.TX.Isolation = "repeatable_read" },
		"server default": func(c *config.Config) {
			sep := "?"
			if strings.Contains(c.Database.URL, "?") {
				sep = "&"
			}
			c.Database.URL += sep + "default_transaction_isolation=repeatable%20read"
		},
	} {
		t.Run(name, func(t *testing.T) {
			url := parallelServer(t, 3, func(c *config.Config) {
				headersIdentity(c)
				mutate(c)
			})
			execAll(t, testConn(t), `ALTER FUNCTION par.cell_after(float8) SECURITY DEFINER`)
			ctx, cancel := context.WithCancel(context.Background())
			writer := testConn(t)
			done := make(chan struct{})
			go func() {
				defer close(done)
				for ctx.Err() == nil {
					_, _ = writer.Exec(context.Background(), `UPDATE par.cell SET n = n + 1 WHERE id = 1`)
				}
			}()
			seen := map[int]bool{}
			for range 20 {
				got := postRaw(t, url, `{ a: cellAfter(seconds: 0.02) b: cellAfter(seconds: 0) c: cellAfter(seconds: 0.01) }`, nil)
				var out struct{ Data map[string]int }
				if err := json.Unmarshal([]byte(got), &out); err != nil {
					t.Fatal(err)
				}
				if out.Data["a"] != out.Data["b"] || out.Data["b"] != out.Data["c"] || len(out.Data) != 3 {
					t.Errorf("fields disagree: %s", got)
				}
				seen[out.Data["a"]] = true
			}
			cancel()
			<-done
			if len(seen) < 2 {
				t.Error("the row never changed")
			}
		})
	}
}

// TestParallelFieldsErrors: errors keep the order of the fields and leave
// the other fields alone, and equal those of a sequential run.
func TestParallelFieldsErrors(t *testing.T) {
	const q = `{ a: slowFail(n: 1) b: slowWho(n: 2) c: slowFail(n: 3) d: slowWho(n: 4) }`
	for _, iso := range []string{"read_committed", "repeatable_read"} {
		run := func(t *testing.T, fields int, query string, mutate func(*config.Config), headers map[string]string) string {
			t.Helper()
			return postRaw(t, parallelServer(t, fields, func(c *config.Config) {
				headersIdentity(c)
				c.TX.Isolation = iso
				if mutate != nil {
					mutate(c)
				}
			}), query, headers)
		}
		t.Run(iso, func(t *testing.T) {
			got, want := run(t, 4, q, nil, nil), run(t, 1, q, nil, nil)
			if got != want || strings.Index(got, "failure 1") > strings.Index(got, "failure 3") || !strings.Contains(got, `"b":"2|anonymous"`) {
				t.Errorf("got  %s\nwant %s", got, want)
			}
			role := map[string]string{"X-Pdbq-Claim-Role": "no_such_role"}
			if got, want := run(t, 4, q, nil, role), run(t, 1, q, nil, role); got != want {
				t.Errorf("unknown role\ngot  %s\nwant %s", got, want)
			}
			retry := func(c *config.Config) { c.TX.MaxRetries = 2 }
			if got := run(t, 4, `{ a: flaky b: slowValue(n: 1) }`, retry, nil); got != `{"data":{"a":1,"b":1}}` {
				t.Errorf("serialization failure not retried: %s", got)
			}
			if iso == "repeatable_read" {
				return
			}
			if got := run(t, 4, `{ a: flaky b: slowValue(n: 1) }`, nil, nil); !strings.Contains(got, "pg:40001") || !strings.Contains(got, `"b":1`) {
				t.Errorf("serialization failure without retries: %s", got)
			}
		})
	}
}

// TestParallelFieldsCancel: a cancelled request cancels every statement.
func TestParallelFieldsCancel(t *testing.T) {
	for _, iso := range []string{"read_committed", "repeatable_read"} {
		t.Run(iso, func(t *testing.T) {
			url := parallelServer(t, 3, func(c *config.Config) { c.TX.Isolation = iso })
			conn := testConn(t)
			running := func() (n int) {
				t.Helper()
				if err := conn.QueryRow(context.Background(), `SELECT count(*) FROM pg_stat_activity
					WHERE state = 'active' AND query LIKE '%cell_after%' AND pid <> pg_backend_pid()`).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			waitRunning := func(want int) {
				t.Helper()
				deadline := time.Now().Add(5 * time.Second)
				for running() != want {
					if time.Now().After(deadline) {
						t.Fatalf("%d statements running, want %d", running(), want)
					}
					time.Sleep(10 * time.Millisecond)
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, url+"/graphql",
				bytes.NewReader([]byte(`{"query":"{ a: cellAfter(seconds: 30) b: cellAfter(seconds: 30) c: cellAfter(seconds: 30) d: cellAfter(seconds: 30) }"}`)))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			done := make(chan struct{})
			go func() {
				defer close(done)
				if res, err := http.DefaultClient.Do(req); err == nil {
					_ = res.Body.Close()
				}
			}()
			waitRunning(3)
			cancel()
			<-done
			waitRunning(0)
			if got := postRaw(t, url, `{ a: slowValue(n: 1) b: slowValue(n: 2) }`, nil); got != `{"data":{"a":1,"b":2}}` {
				t.Errorf("after the cancellation: %s", got)
			}
		})
	}
}
