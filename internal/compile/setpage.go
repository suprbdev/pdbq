package compile

import (
	"fmt"
	"strconv"

	"github.com/vektah/gqlparser/v2/ast"

	"github.com/suprbdev/pdbcore/introspect"
	"github.com/suprbdev/pdbq/internal/schema"
)

// CutMark is the JSON text of the item that ends a list cut at
// [Statement.CutAt]: it takes the place of the first row left out, and the
// executor removes it and reports the list. Its spacing sets it apart from
// data: PostgreSQL's json functions and jsonb output never space an object
// this way.
const CutMark = `{  "pdbqCut":true  }`

// setPage is the slice of a set-returning function's rows that a list field
// returns.
type setPage struct {
	// clause is the LIMIT (and OFFSET) of the slice, starting on a new line.
	clause string
	// skips is set when the slice starts after the first row.
	skips bool
	// last is the position, counted from 1 before OFFSET applies, of the
	// slice's last row when a row after it means the list was cut; "" when
	// the request chose the size.
	last string
}

// setPage resolves the first and offset arguments of f, a list returned by
// a set-returning function, when paged says they page it (see
// schema.FieldMeta.Paged). Without first the list holds maxPageSize items,
// and the slice reads one row more to tell whether that cut it.
func (s *stmt) setPage(f *ast.Field, paged bool) (setPage, error) {
	offset := ""
	if paged {
		if v, ok := s.argValue(f, "offset"); ok {
			if n, ok := toInt(v); ok {
				if n < 0 {
					return setPage{}, errUser("offset must be >= 0")
				}
				offset = s.param(int(n)) + "::bigint"
			}
		}
	}
	page := func(limit int) string {
		c := "\nLIMIT " + strconv.Itoa(limit)
		if offset != "" {
			c += "\nOFFSET " + offset
		}
		return c
	}
	if paged {
		if v, ok := s.argValue(f, "first"); ok {
			if n, ok := toInt(v); ok {
				if n < 0 {
					return setPage{}, errUser("first must be >= 0")
				}
				if n > int64(s.maxPageSize) {
					return setPage{}, errPageSize("first", int(n), s.maxPageSize)
				}
				return setPage{clause: page(int(n)), skips: offset != ""}, nil
			}
		}
	}
	s.cuts = true
	last := strconv.Itoa(s.maxPageSize)
	if offset != "" {
		last = "(" + last + " + " + offset + ")"
	}
	return setPage{clause: page(s.maxPageSize + 1), skips: offset != "", last: last}, nil
}

// column renders the select list entry numbering the slice's rows as n for
// items, with its leading comma.
func (p setPage) column() string {
	if p.last == "" {
		return ""
	}
	return ", row_number() OVER () AS n"
}

// item renders the list item of the row at alias from value, its json
// expression.
func (p setPage) item(value, alias string) string {
	if p.last == "" {
		return value
	}
	return cutItem(value, alias+".n", p.last)
}

// cutItem is the list item of the row numbered by the expression pos: value,
// or CutMark for the row after position last.
func cutItem(value, pos, last string) string {
	return fmt.Sprintf("CASE WHEN %s > %s THEN %s::json ELSE %s END", pos, last, quoteLiteral(CutMark), value)
}

// setRows renders the scalar subquery body aggregating the rows of call, a
// set-returning function call, into a JSON array: SELECT <array> AS data
// FROM <rows>. jsonExpr and laterals compile the selection over rowAlias;
// they run only for the slice's rows, not for the ones it skips.
func (s *stmt) setRows(page setPage, call, rowAlias, jsonExpr string, laterals []string) string {
	sub := s.alias("s")
	if page.skips {
		number := ""
		if page.last != "" {
			number = ", row_number() OVER () AS __rn"
		}
		rows := fmt.Sprintf("SELECT *%s\nFROM %s AS %s%s", number, call, rowAlias, page.clause)
		value := jsonExpr
		if page.last != "" {
			value = cutItem(value, rowAlias+".__rn", page.last)
		}
		return fmt.Sprintf("SELECT coalesce(json_agg(%s), '[]'::json) AS data\nFROM (\n%s\n) AS %s%s",
			value, indent(rows), rowAlias, joinLaterals(laterals))
	}
	return fmt.Sprintf("SELECT coalesce(json_agg(%s), '[]'::json) AS data\nFROM (\n%s\n) AS %s",
		page.item(sub+".data", sub),
		indent(fmt.Sprintf("SELECT %s AS data%s\nFROM %s AS %s%s%s", jsonExpr, page.column(), call, rowAlias, joinLaterals(laterals), page.clause)),
		sub)
}

// setValues is setRows for a function returning composite or scalar values
// (shape): value is the JSON expression of one, read at alias.v.
func (s *stmt) setValues(page setPage, fn *introspect.Function, shape fnShape, call, alias, value string) string {
	from := call + " AS " + alias + "(v)"
	cat := s.c.Built.Catalog
	switch {
	case shape == fnComposite:
		// In the select list a NULL composite stays NULL; in FROM it would
		// be a row of NULLs.
		from = fmt.Sprintf("(SELECT %s AS v) AS %s", call, alias)
	case cat.Composite(fn.ReturnTypeSchema, fn.ReturnType) != nil:
		// A column alias would name the composite's first attribute.
		from = fmt.Sprintf("(SELECT __r AS v FROM %s AS __r) AS %s", call, alias)
	}
	if page.last != "" {
		value = "to_json(" + value + ")"
	}
	return fmt.Sprintf("SELECT coalesce(json_agg(%s), '[]'::json) AS data\nFROM (\n%s\n) AS %s",
		page.item(value, alias),
		indent(fmt.Sprintf("SELECT v%s\nFROM %s%s", page.column(), from, page.clause)), alias)
}

// functionConnection compiles a connection over the rows of table t that
// call, a call of a set-returning function, returns (see
// schema.FieldMeta.Connection). Rows keep the function's order, and cursors
// are offsets into the rows matching the filter. A selection reading the
// whole row set besides the page (totalCount, aggregates) evaluates the
// call once, into a CTE.
func (s *stmt) functionConnection(t *introspect.Table, f *ast.Field, call string, depth int) (string, error) {
	conn := *f
	conn.Arguments = nil
	for _, name := range []string{"first", "offset", "after", "filter"} {
		if a := f.Arguments.ForName(name); a != nil {
			conn.Arguments = append(conn.Arguments, a)
		}
	}
	connType := s.c.Built.TypeForTable[t.Schema+"."+t.Name] + "Connection"
	src := rowSource{table: t, call: call}
	with := ""
	for _, sub := range s.expandFor(f.SelectionSet, connType) {
		m := s.fieldMeta(connType, sub.Name)
		if sub.Name == "totalCount" || m != nil && (m.Kind == schema.KindAggregates || m.Kind == schema.KindGroupedAggregates) {
			src.call = s.alias("f")
			with = fmt.Sprintf("WITH %s AS MATERIALIZED (\n  SELECT * FROM %s\n)\n", src.call, call)
			break
		}
	}
	body, err := s.connectionJSON(src, &conn, "", depth)
	if err != nil {
		return "", err
	}
	return with + body, nil
}

// rowSource is what a connection reads: the rows of table or, with call set,
// those a function call (or the CTE holding its result) returns, which are
// of table's row type and in an order of their own.
type rowSource struct {
	table *introspect.Table
	call  string
}

// from renders the FROM item of src under alias.
func (s *stmt) from(src rowSource, alias string) string {
	if src.call != "" {
		return src.call
	}
	return s.sourceRef(src.table, alias)
}
