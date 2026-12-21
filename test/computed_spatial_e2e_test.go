package e2e

import (
	"context"
	"slices"
	"testing"

	"github.com/suprbdev/pdbq/internal/config"
)

const computedSpatialSchema = "computed_spatial_e2e"

// TestComputedSpatialFilter: a computed column returning geometry or
// geography leaves the spatial operators of table columns in place and takes
// them itself, also in a schema without spatial table columns.
func TestComputedSpatialFilter(t *testing.T) {
	conn := testConn(t)
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), `DROP SCHEMA IF EXISTS `+computedSpatialSchema+` CASCADE`)
	})
	reset := func(t *testing.T, stmts ...string) string {
		t.Helper()
		execAll(t, conn, append([]string{
			`DROP SCHEMA IF EXISTS ` + computedSpatialSchema + ` CASCADE`,
			`CREATE SCHEMA ` + computedSpatialSchema,
		}, stmts...)...)
		return testServer(t, func(c *config.Config) { c.Schema.Schemas = []string{computedSpatialSchema} }).URL
	}
	check := func(t *testing.T, url, filter string, want ...int) {
		t.Helper()
		res := post(t, url, `{ allSpots(filter: {`+filter+`}) { nodes { id } } }`, nil)
		if len(res.Errors) > 0 {
			t.Errorf("%s: %v", filter, res.Errors)
			return
		}
		if got := nodeIDs(siteNodes(t, res.Data["allSpots"])); !slices.Equal(got, want) {
			t.Errorf("%s: ids = %v, want %v", filter, got, want)
		}
	}

	t.Run("with a spatial table column", func(t *testing.T) {
		url := reset(t,
			`CREATE TABLE `+computedSpatialSchema+`.spot (id int PRIMARY KEY, geom geometry(Point, 4326))`,
			`CREATE INDEX ON `+computedSpatialSchema+`.spot USING gist (geom)`,
			`INSERT INTO `+computedSpatialSchema+`.spot VALUES (1, 'SRID=4326;POINT(0 0)'), (2, 'SRID=4326;POINT(10 10)'), (3, NULL)`,
			`CREATE FUNCTION `+computedSpatialSchema+`.spot_buffered(s `+computedSpatialSchema+`.spot) RETURNS geometry
				LANGUAGE sql STABLE AS 'SELECT st_buffer(s.geom, 1)'`,
			`CREATE FUNCTION `+computedSpatialSchema+`.spot_zone(s `+computedSpatialSchema+`.spot) RETURNS geography
				LANGUAGE sql STABLE AS 'SELECT s.geom::geography'`,
		)
		check(t, url, `geom: {bboxIntersects2D: "SRID=4326;POLYGON((-1 -1,1 -1,1 1,-1 1,-1 -1))"}`, 1)
		check(t, url, `geom: {intersects: {type: "Point", coordinates: [0.5, 0]}}`)
		check(t, url, `buffered: {intersects: {type: "Point", coordinates: [0.5, 0]}}`, 1)
		check(t, url, `buffered: {bboxIntersects: {minX: 9, minY: 9, maxX: 9.5, maxY: 9.5}}`, 2)
		check(t, url, `buffered: {isNull: true}`, 3)
		check(t, url, `zone: {dwithin: {geometry: {type: "Point", coordinates: [0, 0.001]}, distance: 200}}`, 1)
		check(t, url, `zone: {within: "POLYGON((9 9,11 9,11 11,9 11,9 9))"}`, 2)
	})

	t.Run("without spatial table columns", func(t *testing.T) {
		url := reset(t,
			`CREATE TABLE `+computedSpatialSchema+`.spot (id int PRIMARY KEY, x float8, y float8)`,
			`INSERT INTO `+computedSpatialSchema+`.spot VALUES (1, 0, 0), (2, 10, 10)`,
			`CREATE FUNCTION `+computedSpatialSchema+`.spot_point(s `+computedSpatialSchema+`.spot) RETURNS geometry
				LANGUAGE sql STABLE AS 'SELECT st_setsrid(st_makepoint(s.x, s.y), 4326)'`,
		)
		check(t, url, `point: {bboxIntersects: {minX: 9, minY: 9, maxX: 11, maxY: 11}}`, 2)
	})
}
