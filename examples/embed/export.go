package main

import (
	"context"
	"errors"
	"strings"

	"github.com/suprbdev/pdbq"
)

const maxExportRows = 10000

// export adds csv to the connections of a table: its filtered rows as CSV
// lines of integer columns, in an order and up to a limit of their own.
type export struct {
	table   string
	columns []string
}

func (export) Name() string  { return "export" }
func (export) Priority() int { return 500 }

func (e export) TransformSchema(_ context.Context, b *pdbq.SchemaBuilder) error {
	args := []pdbq.Arg{{Name: "limit", Type: "Int!", Default: "1000"}}
	if enum := b.OrderByType(e.table); enum != "" {
		args = append(args, pdbq.Arg{Name: "orderBy", Type: "[" + enum + "!]"})
	}
	err := b.AddConnectionField(e.table, pdbq.ConnectionField{
		Name:        "csv",
		Type:        "CSV!",
		Description: "The rows as CSV, whatever page the connection returns.",
		Args:        args,
		Columns:     e.columns,
		Compile:     e.compile,
	})
	if errors.Is(err, pdbq.ErrNotExposed) {
		return nil
	}
	if err != nil {
		return err
	}
	b.AddScalar("CSV", "Comma-separated values, one line per row.")
	return nil
}

func (e export) compile(c *pdbq.ConnectionFieldContext) (string, error) {
	limit := c.Args["limit"].(int64)
	if limit < 1 || limit > maxExportRows {
		return "", pdbq.UserErrorf("limit must be between 1 and %d", maxExportRows)
	}
	order, err := c.OrderBy("orderBy")
	if err != nil {
		return "", err
	}
	cells := make([]string, len(e.columns))
	for i, name := range e.columns {
		cells[i] = "coalesce(" + c.Column(name) + "::text, '')"
	}
	lines := c.NewAlias("lines")
	return `SELECT coalesce(string_agg(line, E'\n' ORDER BY n), '') FROM (
  SELECT ` + strings.Join(cells, " || ',' || ") + ` AS line, row_number() OVER (` + order + `) AS n
  FROM ` + c.From + ` WHERE ` + c.Where + `
  ORDER BY n LIMIT ` + c.Bind(limit, "int") + `
) AS ` + lines, nil
}
