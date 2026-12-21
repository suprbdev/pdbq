package compile

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"

	"github.com/vektah/gqlparser/v2/ast"

	"github.com/suprbdev/pdbq/internal/schema"
)

// overRows reports whether m is a connection field computed over the
// connection's whole filtered row set (see connectionField).
func overRows(m *schema.FieldMeta) bool {
	if m == nil {
		return false
	}
	switch m.Kind {
	case schema.KindAggregates, schema.KindGroupedAggregates, schema.KindConnectionField:
		return true
	}
	return false
}

// connectionField compiles the overRows field f of the connection conn over
// src into a scalar subquery. The subquery reads the connection's filtered
// row set (the filter and condition arguments of conn plus the parent
// correlation extraCond, with its %%ALIAS%% placeholder) and never its page,
// like totalCount.
func (s *stmt) connectionField(src rowSource, conn, f *ast.Field, meta *schema.FieldMeta, extraCond string, depth int) (string, error) {
	if depth > s.maxDepth {
		return "", errDepth(s.maxDepth)
	}
	alias := s.alias("a")
	if src.call != "" {
		if s.repeating == nil {
			s.repeating = map[string]bool{}
		}
		s.repeating[alias] = true
	}
	cond, err := s.rowsCond(src.table, conn, alias, strings.ReplaceAll(extraCond, "%%ALIAS%%", alias))
	if err != nil {
		return "", err
	}
	rows := connRows{stmt: s, src: src, conn: conn, field: f, alias: alias, from: s.from(src, alias) + " AS " + alias, cond: cond}
	switch meta.Kind {
	case schema.KindAggregates:
		return s.aggregates(rows)
	case schema.KindGroupedAggregates:
		return s.groupedAggregates(rows)
	}
	args, err := s.typedArgs(f)
	if err != nil {
		return "", err
	}
	c := &schema.ConnectionFieldContext{
		Table: src.table, Alias: alias, From: rows.from, Where: "true", Args: args, ConnectionSQL: rows,
	}
	if cond != "" {
		c.Where = "(" + cond + ")"
	}
	sql, err := meta.Compile(c)
	if err != nil {
		return "", err
	}
	return "(" + sql + ")", nil
}

// connRows is the filtered row set of the connection conn that its field
// reads; it implements schema.ConnectionSQL.
type connRows struct {
	stmt        *stmt
	src         rowSource
	conn, field *ast.Field
	alias, from string
	cond        string
}

var _ schema.ConnectionSQL = connRows{}

// where is the WHERE clause of the rows, starting on a new line, or "".
func (r connRows) where() string {
	if r.cond == "" {
		return ""
	}
	return "\nWHERE " + r.cond
}

func (r connRows) Column(name string) string {
	if r.src.table.Column(name) == nil {
		r.stmt.fail(fmt.Errorf("compile: field %s: %s.%s has no column %q", r.field.Name, r.src.table.Schema, r.src.table.Name, name))
	}
	return r.alias + "." + quoteIdent(name)
}

func (r connRows) Bind(v any, pgType string) string { return r.stmt.param(v) + "::" + pgType }

func (r connRows) NewAlias(prefix string) string { return r.stmt.alias(prefix) }

func (r connRows) OrderBy(arg string) (string, error) {
	enum := argTypeName(r.field, arg)
	if r.stmt.c.Built.OrderBy[enum] == nil {
		return "", fmt.Errorf("compile: field %s: argument %q does not take an orderBy enum", r.field.Name, arg)
	}
	v, _, err := r.stmt.typedArg(r.field, arg)
	if err != nil {
		return "", err
	}
	terms := r.stmt.orderTermsOf(r.src.table, r.conn, enum, v, r.alias)
	return strings.TrimPrefix(r.stmt.renderOrder(r.src.table, terms, r.alias, false), "\n"), nil
}

func (r connRows) Object(values map[string]string) (string, error) {
	if r.field.Definition == nil || len(r.field.SelectionSet) == 0 {
		return "", fmt.Errorf("compile: field %s does not return an object", r.field.Name)
	}
	typeName := r.field.Definition.Type.Name()
	var pairs []string
	for _, f := range r.stmt.expandFor(r.field.SelectionSet, typeName) {
		value, ok := values[f.Name]
		switch {
		case f.Name == "__typename":
			value = quoteLiteral(typeName) + "::text"
		case !ok:
			return "", fmt.Errorf("compile: field %s: no value for %s.%s", r.field.Name, typeName, f.Name)
		case len(f.SelectionSet) > 0:
			return "", fmt.Errorf("compile: field %s: %s.%s is an object, which Object cannot render", r.field.Name, typeName, f.Name)
		}
		pairs = append(pairs, quoteLiteral(f.Alias), value)
	}
	return buildJSONObject(pairs), nil
}

// typedArgs returns the arguments of f by name, as typedArg.
func (s *stmt) typedArgs(f *ast.Field) (map[string]any, error) {
	out := map[string]any{}
	if f.Definition == nil {
		return out, nil
	}
	for _, def := range f.Definition.Arguments {
		v, ok, err := s.typedArg(f, def.Name)
		if err != nil {
			return nil, err
		}
		if ok {
			out[def.Name] = v
		}
	}
	return out, nil
}

// typedArg returns the value of the argument name of f converted by
// typedValue, or its default. An argument bound to a variable the request
// did not supply counts as omitted; one without a default is not ok.
func (s *stmt) typedArg(f *ast.Field, name string) (any, bool, error) {
	if f.Definition == nil {
		return nil, false, nil
	}
	def := f.Definition.Arguments.ForName(name)
	if def == nil {
		return nil, false, nil
	}
	val := def.DefaultValue
	if a := f.Arguments.ForName(name); a != nil {
		val = a.Value
		if val.Kind == ast.Variable {
			if _, ok := s.req.Vars[val.Raw]; !ok {
				val = def.DefaultValue
			}
		}
	}
	if val == nil {
		return nil, false, nil
	}
	v, err := val.Value(s.req.Vars)
	if err != nil {
		return nil, false, err
	}
	v, err = s.typedValue(def.Type, v, name)
	return v, err == nil, err
}

// typedValue converts v, an input value of type t as a literal or a
// variable holds it, to one Go type per GraphQL type (see
// schema.ConnectionFieldContext.Args), wrapping a single value given for a
// list and applying the defaults of input object fields. path names the
// value in errors.
func (s *stmt) typedValue(t *ast.Type, v any, path string) (any, error) {
	if v == nil {
		return nil, nil
	}
	if t.Elem != nil {
		rv := reflect.ValueOf(v)
		if rv.Kind() != reflect.Slice {
			item, err := s.typedValue(t.Elem, v, path)
			return []any{item}, err
		}
		out := make([]any, rv.Len())
		for i := range out {
			var err error
			if out[i], err = s.typedValue(t.Elem, rv.Index(i).Interface(), path); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	switch t.NamedType {
	case "Int":
		if n, ok := exactInt(v); ok && n >= math.MinInt32 && n <= math.MaxInt32 {
			return n, nil
		}
		return nil, errUser("%s: %v is not a 32-bit integer", path, v)
	case "Float":
		if n, err := toFloat(v); err == nil {
			return n, nil
		}
		return nil, errUser("%s: %v is not a number", path, v)
	case "ID":
		if n, ok := v.(int64); ok {
			return strconv.FormatInt(n, 10), nil
		}
		return v, nil
	}
	def := s.c.Built.Schema.Types[t.NamedType]
	obj, ok := v.(map[string]any)
	if def == nil || def.Kind != ast.InputObject || !ok {
		return v, nil
	}
	out := make(map[string]any, len(obj))
	for _, f := range def.Fields {
		fv, ok := obj[f.Name]
		if !ok {
			if f.DefaultValue == nil {
				continue
			}
			var err error
			if fv, err = f.DefaultValue.Value(nil); err != nil {
				return nil, err
			}
		}
		fv, err := s.typedValue(f.Type, fv, path+"."+f.Name)
		if err != nil {
			return nil, err
		}
		out[f.Name] = fv
	}
	return out, nil
}

// exactInt returns v as an integer, unless it is a number with a fraction.
func exactInt(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		return int64(n), n == math.Trunc(n) && math.Abs(n) < 1<<53
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	}
	return toInt(v)
}
