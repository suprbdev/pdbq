package compile

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/vektah/gqlparser/v2/ast"

	"github.com/suprbdev/pdbcore/introspect"
	"github.com/suprbdev/pdbcore/postgis"
	"github.com/suprbdev/pdbq/internal/schema"
)

// connectionAggregate compiles an aggregates or groupedAggregates field of a
// connection over src into a scalar subquery. The subquery scans the
// connection's filtered row set — the filter and condition arguments of conn
// plus the parent correlation extraCond (%%ALIAS%% placeholder) — and never
// its page, like totalCount.
func (s *stmt) connectionAggregate(src rowSource, conn, f *ast.Field, meta *schema.FieldMeta, extraCond string, depth int) (string, error) {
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
	where, err := s.whereClause(src.table, conn, alias, strings.ReplaceAll(extraCond, "%%ALIAS%%", alias))
	if err != nil {
		return "", err
	}
	if meta.Kind == schema.KindGroupedAggregates {
		return s.groupedAggregates(src, f, alias, where)
	}
	obj, err := s.aggregatesJSON(f, alias, "NULL::json")
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("(SELECT %s FROM %s AS %s%s)", obj, s.from(src, alias), alias, where), nil
}

// groupedAggregates renders groupedAggregates: one aggregates object per
// group of the filtered row set, groups ordered by their keys and capped at
// the page-size limit. where is the WHERE clause over alias.
func (s *stmt) groupedAggregates(src rowSource, f *ast.Field, alias, where string) (string, error) {
	gv, _ := s.argValue(f, "groupBy")
	vals, _ := gv.([]any)
	if sv, ok := gv.(string); ok {
		vals = []any{sv}
	}
	if len(vals) == 0 {
		return "", errUser("groupBy needs at least one value")
	}
	specs := s.c.Built.GroupBy[argTypeName(f, "groupBy")]
	exprs := make([]string, len(vals))
	keys := make([]string, len(vals))
	cols := make([]string, len(vals))
	inOrder := make([]string, len(vals))
	order := make([]string, len(vals))
	g := s.alias("g")
	for i, v := range vals {
		name, _ := v.(string)
		gb := specs[name]
		if gb == nil {
			return "", errUser("unknown groupBy value %q", name)
		}
		expr := alias + "." + quoteIdent(gb.Column.Name)
		if gb.SQL != nil {
			expr = gb.SQL(expr)
		}
		key := "__k" + strconv.Itoa(i+1)
		exprs[i] = expr
		keys[i] = s.groupKeyText(expr, gb.Column)
		if !s.identicalIfEqual(gb.Column) {
			keys[i] = "min((" + keys[i] + `) COLLATE "C")`
		}
		cols[i] = expr + " AS " + key
		inOrder[i] = key
		order[i] = g + "." + key
	}
	having := ""
	if hv, ok := s.argValue(f, "having"); ok {
		cond, err := s.havingCond(argTypeName(f, "having"), hv, alias)
		if err != nil {
			return "", err
		}
		if cond != "" {
			having = "\nHAVING " + cond
		}
	}
	obj, err := s.aggregatesJSON(f, alias, "json_build_array("+strings.Join(keys, ", ")+")")
	if err != nil {
		return "", err
	}
	inner := fmt.Sprintf("SELECT %s AS data, %s\nFROM %s AS %s%s\nGROUP BY %s%s\nORDER BY %s\nLIMIT %s",
		obj, strings.Join(cols, ", "), s.from(src, alias), alias, where,
		strings.Join(exprs, ", "), having, strings.Join(inOrder, ", "), strconv.Itoa(s.maxPageSize))
	return fmt.Sprintf("(SELECT coalesce(json_agg(%s.data ORDER BY %s), '[]'::json) FROM (\n%s\n) AS %s)",
		g, strings.Join(order, ", "), indent(inner), g), nil
}

// identicalTypes are the built-in types whose equal values are identical, so
// that a group has one key text whichever of its rows renders it.
var identicalTypes = map[string]bool{
	"bool": true, "int2": true, "int4": true, "int8": true, "oid": true, "uuid": true, "bytea": true,
	"text": true, "varchar": true, "name": true, "char": true,
	"date": true, "time": true, "timestamp": true, "timestamptz": true,
}

// identicalIfEqual reports whether equal values of c (or of its elements) are
// known to be identical. They are not in a citext column (case variants), a
// numeric one (1.0 and 1.00), a float one (0 and -0) or one with a
// nondeterministic collation, for example.
func (s *stmt) identicalIfEqual(c *introspect.Column) bool {
	name := strings.TrimPrefix(c.PGType, "_")
	if identicalTypes[name] {
		return !c.NondeterministicCollation
	}
	return s.c.Built.Catalog.Enum(schema.ValueType(c)) != nil
}

// groupKeyText renders one row's group key as text, like the column's own
// output: scalars by their JSON string or number text, json/jsonb values
// (and arrays) as JSON text, so a JSON null, a JSON string "1" and a number
// 1 stay distinct from each other and from SQL NULL. Unless equal values are
// identical (identicalIfEqual), the caller takes the group's min under the C
// collation, so the group yields the same representative on every run.
func (s *stmt) groupKeyText(expr string, c *introspect.Column) string {
	if c.IsArray {
		if mapped, ok := s.enumArrayJSON(expr, c); ok {
			return mapped + "::text"
		}
		return "to_jsonb(" + expr + ")::text"
	}
	if base := strings.TrimPrefix(c.PGType, "_"); base == "json" || base == "jsonb" {
		return "to_jsonb(" + expr + ")::text"
	}
	if postgis.FlavourOf(c.PGType).Spatial() {
		return "to_jsonb(" + postgis.OutputSQL(expr, postgis.Output{}) + ") #>> '{}'"
	}
	return "to_jsonb(" + s.exprJSON(expr, c) + ") #>> '{}'"
}

// aggregatesJSON renders the selection of an aggregates object (the
// <Type>Aggregates type) over the rows at alias as one json object; keys is
// the expression of its keys field.
func (s *stmt) aggregatesJSON(f *ast.Field, alias, keys string) (string, error) {
	if f.Definition == nil {
		return "", fmt.Errorf("compile: field %s: missing definition", f.Name)
	}
	typeName := f.Definition.Type.Name()
	var pairs []string
	for _, sub := range s.expandFor(f.SelectionSet, typeName) {
		key := quoteLiteral(sub.Alias)
		if sub.Name == "__typename" {
			pairs = append(pairs, key, quoteLiteral(typeName)+"::text")
			continue
		}
		meta := s.fieldMeta(typeName, sub.Name)
		if meta == nil || sub.Definition == nil {
			return "", fmt.Errorf("compile: no metadata for %s.%s", typeName, sub.Name)
		}
		switch meta.Kind {
		case schema.KindAggregateValue:
			pairs = append(pairs, key, s.exprJSON(s.aggregateExpr(meta.Aggregate, alias), meta.Aggregate.ResultColumn()))
		case schema.KindAggregateKeys:
			pairs = append(pairs, key, keys)
		case schema.KindAggregateGroup:
			groupType := sub.Definition.Type.Name()
			var inner []string
			for _, vf := range s.expandFor(sub.SelectionSet, groupType) {
				vkey := quoteLiteral(vf.Alias)
				if vf.Name == "__typename" {
					inner = append(inner, vkey, quoteLiteral(groupType)+"::text")
					continue
				}
				vm := s.fieldMeta(groupType, vf.Name)
				if vm == nil || vm.Kind != schema.KindAggregateValue || vm.Aggregate == nil {
					return "", fmt.Errorf("compile: no metadata for %s.%s", groupType, vf.Name)
				}
				expr := s.aggregateExpr(vm.Aggregate, alias)
				value, ok := s.contribJSON(expr, vm.Aggregate.ResultColumn(), vf.SelectionSet)
				if !ok {
					value = s.exprJSON(expr, vm.Aggregate.ResultColumn())
				}
				inner = append(inner, vkey, value)
			}
			pairs = append(pairs, key, buildJSONObject(inner))
		default:
			return "", fmt.Errorf("compile: field %s.%s (kind %s) is not selectable here", typeName, sub.Name, meta.Kind)
		}
	}
	return buildJSONObject(pairs), nil
}

// aggregateExpr renders the aggregate a over the rows at alias.
func (s *stmt) aggregateExpr(a *schema.Aggregate, alias string) string {
	ref := ""
	if a.Column != nil {
		ref = alias + "." + quoteIdent(a.Column.Name)
	}
	if a.UniqueSQL != nil && !s.repeating[alias] {
		return a.UniqueSQL(ref)
	}
	return a.SQL(ref)
}

// havingCond compiles a <Type>HavingInput value into a boolean expression
// over the aggregates of the group at alias: and/or lists combine nested
// having inputs (an empty one matches every group, so it makes an or
// true), not negates one, and every other field is an aggregate group of
// column operator objects.
func (s *stmt) havingCond(typeName string, v any, alias string) (string, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return "", errUser("having must be an object")
	}
	var conds []string
	for _, key := range sortedFilterKeys(m) {
		val := m[key]
		if val == nil {
			continue
		}
		switch key {
		case "and", "or":
			items, ok := val.([]any)
			if !ok {
				return "", errUser("having %s must be a list", key)
			}
			var subs []string
			mark := len(s.args)
			for _, item := range items {
				sub, err := s.havingCond(typeName, item, alias)
				if err != nil {
					return "", err
				}
				if sub != "" {
					subs = append(subs, sub)
				}
			}
			if key == "or" && len(subs) < len(items) {
				s.args = s.args[:mark]
				continue
			}
			if len(subs) > 0 {
				conds = append(conds, "("+strings.Join(subs, " "+strings.ToUpper(key)+" ")+")")
			}
		case "not":
			sub, err := s.havingCond(typeName, val, alias)
			if err != nil {
				return "", err
			}
			if sub != "" {
				conds = append(conds, "NOT ("+sub+")")
			}
		default:
			sub, err := s.aggregateGroupConds(s.inputFieldType(typeName, key), val, alias)
			if err != nil {
				return "", err
			}
			conds = append(conds, sub...)
		}
	}
	return strings.Join(conds, " AND "), nil
}

// aggregateGroupConds compiles one aggregate group of a having or
// relation-aggregate filter ({id: {greaterThan: 5}}) into one condition per
// column, comparing the bound aggregate over the rows at alias.
func (s *stmt) aggregateGroupConds(groupType string, v any, alias string) ([]string, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errUser("aggregate filter must be an object")
	}
	bindings := s.c.Built.InputAggregates[groupType]
	var conds []string
	for _, key := range sortedFilterKeys(m) {
		if m[key] == nil {
			continue
		}
		a := bindings[key]
		if a == nil {
			return nil, fmt.Errorf("compile: aggregate filter field %s.%s has no binding", groupType, key)
		}
		cond, err := s.refOps(a.ResultColumn(), s.aggregateExpr(a, alias), m[key])
		if err != nil {
			return nil, err
		}
		if cond != "" {
			conds = append(conds, cond)
		}
	}
	return conds, nil
}

// relationAggregateCond compiles the aggregates field of a to-many relation
// filter ({aggregates: {filter: {...}, sum: {id: {greaterThan: 5}}}}): a
// scalar subquery over the related rows (narrowed by filter) whose boolean
// result ANDs the aggregate comparisons. An empty set of related rows
// aggregates to NULL (0 for sum), so comparisons other than on sum fail; a
// NULL comparison counts as false, keeping not: {...} an exact complement.
func (s *stmt) relationAggregateCond(rel *schema.FilterRelation, filterType string, v any, alias string) (string, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return "", errUser("aggregates filter must be an object")
	}
	sub := s.alias("r")
	var where string
	if rel.Forward {
		where = s.fkJoinSQL(rel.FK, alias, sub, true)
	} else {
		where = s.fkJoinSQL(rel.FK, sub, alias, false)
	}
	var conds []string
	for _, key := range sortedFilterKeys(m) {
		val := m[key]
		if val == nil {
			continue
		}
		if key == "filter" {
			scope := s.rankScope
			s.rankScope = false
			cond, err := s.filterCond(rel.Table, rel.FilterType, val, sub)
			s.rankScope = scope
			if err != nil {
				return "", err
			}
			if cond != "" {
				where += " AND (" + cond + ")"
			}
			continue
		}
		group, err := s.aggregateGroupConds(s.inputFieldType(filterType, key), val, sub)
		if err != nil {
			return "", err
		}
		conds = append(conds, group...)
	}
	if len(conds) == 0 {
		return "", nil
	}
	return fmt.Sprintf("coalesce((SELECT %s FROM %s AS %s WHERE %s), false)",
		strings.Join(conds, " AND "), s.sourceRef(rel.Table, sub), sub, where), nil
}

// inputFieldType returns the named type of field on the input object
// typeName, or "" when either is unknown.
func (s *stmt) inputFieldType(typeName, field string) string {
	def := s.c.Built.Schema.Types[typeName]
	if def == nil {
		return ""
	}
	fd := def.Fields.ForName(field)
	if fd == nil {
		return ""
	}
	return fd.Type.Name()
}
