package main

import (
	"context"
	"errors"

	"github.com/suprbdev/pdbq"
)

const maxBuckets = 100

// histogram adds <column>Histogram to the connections of a table: how many
// of the connection's filtered rows fall into each of buckets equal ranges
// between the lowest and the highest value.
type histogram struct {
	table  string
	column string
	field  string
}

func (histogram) Name() string  { return "histogram" }
func (histogram) Priority() int { return 500 }

func (h histogram) TransformSchema(_ context.Context, b *pdbq.SchemaBuilder) error {
	err := b.AddConnectionField(h.table, pdbq.ConnectionField{
		Name:        h.field,
		Type:        "[Int!]!",
		Description: "Number of rows in each of `buckets` equal ranges, from the lowest value to the highest.",
		Args:        []pdbq.Arg{{Name: "buckets", Type: "Int!", Default: "10"}},
		Columns:     []string{h.column},
		Compile:     h.compile,
	})
	if errors.Is(err, pdbq.ErrNotExposed) {
		return nil
	}
	return err
}

func (h histogram) compile(c *pdbq.ConnectionFieldContext) (string, error) {
	buckets := c.Args["buckets"].(int64)
	if buckets < 1 || buckets > maxBuckets {
		return "", pdbq.UserErrorf("buckets must be between 1 and %d", maxBuckets)
	}
	n := c.Bind(buckets, "int")
	rows, bounds, bucket := c.NewAlias("rows"), c.NewAlias("bounds"), c.NewAlias("bucket")
	return `WITH ` + rows + ` AS MATERIALIZED (
  SELECT ` + c.Column(h.column) + `::float8 AS v FROM ` + c.From + ` WHERE ` + c.Where + `
), ` + bounds + ` AS (
  SELECT min(v) AS lo, max(v) AS hi FROM ` + rows + `
)
SELECT json_agg(size ORDER BY i) FROM (
  SELECT i, count(` + rows + `.v) AS size
  FROM generate_series(1, ` + n + `) AS i
  CROSS JOIN ` + bounds + `
  LEFT JOIN ` + rows + ` ON i = CASE WHEN lo = hi THEN 1 ELSE least(width_bucket(v, lo, hi, ` + n + `), ` + n + `) END
  GROUP BY i
) AS ` + bucket, nil
}
