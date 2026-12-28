package compile

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/suprbdev/pdbcore/introspect"
	"github.com/suprbdev/pdbcore/postgis"
	"github.com/suprbdev/pdbq/internal/contribtype"
	"github.com/suprbdev/pdbq/internal/schema"
)

// spatialValueExpr renders a GeoJSON/WKT input value for col as a PostGIS
// constructor over a single parameter, applying the column's typmod SRID (see
// postgis.ParseFor). Arrays build the element expressions individually
// and collect them into an ARRAY[...] literal — the element count comes from
// the query shape, and every coordinate still travels as a parameter.
func (s *stmt) spatialValueExpr(col *introspect.Column, v any) (string, error) {
	f, srid := postgis.FlavourOf(col.PGType), columnSRID(col)
	if !col.IsArray {
		val, err := postgis.ParseFor(v, f, srid)
		if err != nil {
			return "", errUser("%s", err.Error())
		}
		return val.SQL(s.param(val.Param)), nil
	}
	list, ok := v.([]any)
	if !ok {
		return "", errUser("spatial list value must be a list")
	}
	parts := make([]string, len(list))
	for i, item := range list {
		if item == nil {
			parts[i] = "NULL::" + f.String()
			continue
		}
		val, err := postgis.ParseFor(item, f, srid)
		if err != nil {
			return "", errUser("%s", err.Error())
		}
		parts[i] = val.SQL(s.param(val.Param))
	}
	if len(parts) == 0 {
		return "ARRAY[]::" + f.String() + "[]", nil
	}
	return "ARRAY[" + strings.Join(parts, ", ") + "]::" + f.String() + "[]", nil
}

// filterCond compiles a <Type>Filter input value into a boolean SQL
// expression over alias, or "" when the filter is empty. An empty filter
// matches every row, so an or list holding one matches every row too.
func (s *stmt) filterCond(t *introspect.Table, filterType string, v any, alias string) (string, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return "", errUser("filter must be an object")
	}
	cols := s.c.Built.InputColumns[filterType]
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
				return "", errUser("filter %s must be a list", key)
			}
			var subs []string
			mark := len(s.args)
			scope := s.rankScope
			s.rankScope = scope && key == "and"
			for _, item := range items {
				sub, err := s.filterCond(t, filterType, item, alias)
				if err != nil {
					return "", err
				}
				if sub != "" {
					subs = append(subs, sub)
				}
			}
			s.rankScope = scope
			if key == "or" && len(subs) < len(items) {
				s.args = s.args[:mark]
				continue
			}
			if len(subs) == 0 {
				continue
			}
			op := " AND "
			if key == "or" {
				op = " OR "
			}
			conds = append(conds, "("+strings.Join(subs, op)+")")
		case "not":
			scope := s.rankScope
			s.rankScope = false
			sub, err := s.filterCond(t, filterType, val, alias)
			s.rankScope = scope
			if err != nil {
				return "", err
			}
			if sub != "" {
				conds = append(conds, "NOT ("+sub+")")
			}
		default:
			colName, ok := cols[key]
			if !ok {
				// Plugin-added filter fields (advanced_filters): relations
				// compile to EXISTS subqueries, computed columns to function
				// calls over the current row.
				if rel := s.c.Built.FilterRelations[filterType][key]; rel != nil {
					cond, err := s.relationCond(rel, s.inputFieldType(filterType, key), val, alias)
					if err != nil {
						return "", err
					}
					if cond != "" {
						conds = append(conds, cond)
					}
					continue
				}
				if cv := s.c.Built.FilterContrib[filterType][key]; cv != nil {
					cond, err := s.contribFilterCond(t, cv, val, alias)
					if err != nil {
						return "", err
					}
					if cond != "" {
						conds = append(conds, cond)
					}
					continue
				}
				if fn := s.c.Built.FilterComputed[filterType][key]; fn != nil {
					cond, err := s.computedCond(t, fn, val, alias)
					if err != nil {
						return "", err
					}
					if cond != "" {
						conds = append(conds, cond)
					}
					continue
				}
				return "", fmt.Errorf("compile: filter field %q has no column mapping", key)
			}
			col := t.Column(colName)
			if col == nil {
				return "", fmt.Errorf("compile: filter column %q not found", colName)
			}
			cond, err := s.columnOps(col, val, alias)
			if err != nil {
				return "", err
			}
			if cond != "" {
				conds = append(conds, cond)
			}
		}
	}
	return strings.Join(conds, " AND "), nil
}

// conditionCond compiles a <Type>Condition input value: each provided field
// is an equality test on its column, an explicit null compiles to IS NULL
// (like isNull, null-ness is part of the query shape, not a parameter), and
// all tests are ANDed.
func (s *stmt) conditionCond(t *introspect.Table, condType string, v any, alias string) (string, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return "", errUser("condition must be an object")
	}
	cols := s.c.Built.InputColumns[condType]
	var conds []string
	for _, key := range sortedFilterKeys(m) {
		colName, ok := cols[key]
		if !ok {
			return "", fmt.Errorf("compile: condition field %q has no column mapping", key)
		}
		col := t.Column(colName)
		if col == nil {
			return "", fmt.Errorf("compile: condition column %q not found", colName)
		}
		ref := alias + "." + quoteIdent(col.Name)
		if m[key] == nil {
			conds = append(conds, ref+" IS NULL")
			continue
		}
		operand := s.valueExpr
		if col.PGType == "_json" || comparesAsText(col, equality) {
			operand = s.equalityOperand
		}
		conds = append(conds, s.comparable(col, ref, equality)+" "+s.contrib(col).Operator("=")+" "+operand(col, m[key]))
	}
	return strings.Join(conds, " AND "), nil
}

// sortedFilterKeys yields deterministic condition order for golden tests.
func sortedFilterKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	// insertion order is lost in maps; sort lexicographically.
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}

// relationCond compiles a relation filter field. To-one relations take the
// related table's filter directly; to-many relations take a
// {some|none|every} wrapper over it. Existence variants (<rel>Exists)
// take a Boolean: true compiles to a bare EXISTS over the join,
// false to NOT EXISTS. Like isNull, the Boolean is part of the query shape,
// not a parameter. The wrapper's aggregates field (aggregates plugin,
// wrapperType names the wrapper input) compares aggregates over the related
// rows.
func (s *stmt) relationCond(rel *schema.FilterRelation, wrapperType string, v any, alias string) (string, error) {
	if rel.Exists {
		b, ok := v.(bool)
		if !ok {
			return "", errUser("relation existence filter must be a boolean")
		}
		quant := "some"
		if !b {
			quant = "none"
		}
		return s.relationExists(rel, map[string]any{}, alias, quant)
	}
	if rel.ToOne() {
		return s.relationExists(rel, v, alias, "some")
	}
	m, ok := v.(map[string]any)
	if !ok {
		return "", errUser("relation filter must be an object")
	}
	var conds []string
	for _, quant := range sortedFilterKeys(m) {
		val := m[quant]
		if val == nil {
			continue
		}
		switch quant {
		case "some", "none", "every":
			cond, err := s.relationExists(rel, val, alias, quant)
			if err != nil {
				return "", err
			}
			if cond != "" {
				conds = append(conds, cond)
			}
		case "aggregates":
			cond, err := s.relationAggregateCond(rel, s.inputFieldType(wrapperType, quant), val, alias)
			if err != nil {
				return "", err
			}
			if cond != "" {
				conds = append(conds, cond)
			}
		default:
			return "", errUser("unknown relation quantifier %q", quant)
		}
	}
	return strings.Join(conds, " AND "), nil
}

// relationExists renders one (NOT) EXISTS subquery joining the related table
// to the current row: some = EXISTS(match), none = NOT EXISTS(match),
// every = NOT EXISTS(NOT match).
func (s *stmt) relationExists(rel *schema.FilterRelation, v any, alias, quant string) (string, error) {
	sub := s.alias("r")
	var where string
	if rel.Forward {
		where = s.fkJoinSQL(rel.FK, alias, sub, true)
	} else {
		where = s.fkJoinSQL(rel.FK, sub, alias, false)
	}
	scope := s.rankScope
	s.rankScope = false
	cond, err := s.filterCond(rel.Table, rel.FilterType, v, sub)
	s.rankScope = scope
	if err != nil {
		return "", err
	}
	if quant == "every" {
		if cond == "" {
			return "", nil // every row trivially matches an empty filter
		}
		where += " AND NOT (" + cond + ")"
	} else if cond != "" {
		where += " AND (" + cond + ")"
	}
	prefix := "EXISTS"
	if quant == "none" || quant == "every" {
		prefix = "NOT EXISTS"
	}
	return fmt.Sprintf("%s (SELECT 1 FROM %s AS %s WHERE %s)",
		prefix, s.sourceRef(rel.Table, sub), sub, where), nil
}

// computedCond compiles operator conditions over a computed column: the
// bound row-type function called on the current row.
func (s *stmt) computedCond(t *introspect.Table, fn *introspect.Function, v any, alias string) (string, error) {
	ret := &introspect.Column{Name: fn.Name, PGType: fn.ReturnType, TypeSchema: fn.ReturnTypeSchema}
	if fn.ReturnDomain != "" {
		ret = s.fnReturnColumn(fn)
	}
	return s.refOps(ret, computedCallSQL(fn, t, alias), v)
}

// columnOps compiles one column's operator object ({equalTo: .., greaterThan: ..}).
func (s *stmt) columnOps(col *introspect.Column, v any, alias string) (string, error) {
	return s.refOps(col, alias+"."+quoteIdent(col.Name), v)
}

// refOps compiles an operator object against an arbitrary SQL value
// expression; col carries the type information driving coercion.
func (s *stmt) refOps(col *introspect.Column, ref string, v any) (string, error) {
	ops, ok := v.(map[string]any)
	if !ok {
		return "", fmt.Errorf("compile: filter for column %q must be an operator object", col.Name)
	}
	ci := s.contrib(col)
	var config any
	if ci.Kind == contribtype.FullText {
		config = ops["config"]
		if s, ok := config.(string); ok && s == "" {
			return "", errUser("config must name a text search configuration")
		}
	}
	var conds []string
	for _, op := range sortedFilterKeys(ops) {
		val := ops[op]
		if val == nil || (op == "config" && ci.Kind == contribtype.FullText) {
			continue
		}
		val = fullTextOperand(ci, op, val, config)
		cond, err := s.oneOp(col, ref, op, val)
		if err != nil {
			return "", err
		}
		conds = append(conds, cond)
	}
	return strings.Join(conds, " AND "), nil
}

// distinctOp compiles distinctFrom and notDistinctFrom: notEqualTo and
// equalTo that treat a NULL ref as an ordinary value, so neither yields NULL
// and not: {...} is an exact complement. The operand is never NULL. The SQL is
// built on the type's own <> and = instead of IS [NOT] DISTINCT FROM, which
// resolves = through the search_path and cannot use an index.
func (s *stmt) distinctOp(col *introspect.Column, ref, op string, val any) (string, error) {
	if op == "distinctFrom" {
		cond, err := s.oneOp(col, ref, "notEqualTo", val)
		if err != nil {
			return "", err
		}
		return "(" + cond + ") IS NOT FALSE", nil
	}
	cond, err := s.oneOp(col, ref, "equalTo", val)
	if err != nil {
		return "", err
	}
	return "(" + cond + " AND " + ref + " IS NOT NULL)", nil
}

func (s *stmt) oneOp(col *introspect.Column, ref, op string, val any) (string, error) {
	if op == "distinctFrom" || op == "notDistinctFrom" {
		return s.distinctOp(col, ref, op, val)
	}
	if positive, ok := negations[op]; ok && noUnequalTypes[col.PGType] {
		cond, err := s.oneOp(col, ref, positive, val)
		if err != nil {
			return "", err
		}
		return "NOT (" + cond + ")", nil
	}
	// Spatial columns have their own operator vocabulary; the scalar
	// comparisons below are meaningless (and mostly rejected) for PostGIS
	// types, so they never reach a geometry column.
	if f := postgis.FlavourOf(col.PGType); f.Spatial() {
		return s.spatialOp(f, columnSRID(col), ref, op, val)
	}
	if postgis.IsRaster(col.PGType) && !col.IsArray {
		return s.rasterOp(ref, op, val)
	}
	ci := s.contrib(col)
	if ci.Owned() && ci.Kind != contribtype.Citext {
		return s.contribOp(ci, ref, op, val)
	}
	if ci.Kind == contribtype.Citext {
		if sql, ok, err := s.citextOp(ci, ref, op, val); ok {
			return sql, err
		}
	}
	column := ref
	switch op {
	case "isNull":
	case "lessThan", "lessThanOrEqualTo", "greaterThan", "greaterThanOrEqualTo":
		ref = s.comparable(col, ref, ordering)
	case "like", "startsWith", "endsWith", "includes", "likeInsensitive", "startsWithInsensitive",
		"endsWithInsensitive", "includesInsensitive", "equalToInsensitive":
		if !likeTypes[col.PGType] {
			ref += "::text"
		}
	default:
		ref = s.comparable(col, ref, equality)
	}
	switch op {
	case "equalTo":
		return ref + " = " + s.equalityOperand(col, val), nil
	case "notEqualTo":
		return ref + " <> " + s.equalityOperand(col, val), nil
	case "in":
		return ref + " = ANY(" + s.listParam(col, val) + ")", nil
	case "notIn":
		return ref + " <> ALL(" + s.listParam(col, val) + ")", nil
	case "isNull":
		if b, _ := val.(bool); b {
			return ref + " IS NULL", nil
		}
		return ref + " IS NOT NULL", nil
	case "lessThan":
		return ref + " < " + s.comparisonOperand(col, val, ordering), nil
	case "lessThanOrEqualTo":
		return ref + " <= " + s.comparisonOperand(col, val, ordering), nil
	case "greaterThan":
		return ref + " > " + s.comparisonOperand(col, val, ordering), nil
	case "greaterThanOrEqualTo":
		return ref + " >= " + s.comparisonOperand(col, val, ordering), nil
	case "like":
		return ref + " LIKE " + s.param(val), nil
	case "likeInsensitive":
		return ref + " ILIKE " + s.param(val), nil
	case "startsWith":
		str, _ := val.(string)
		return ref + " LIKE " + s.param(escapeLike(str)+"%"), nil
	case "endsWith":
		str, _ := val.(string)
		return ref + " LIKE " + s.param("%"+escapeLike(str)), nil
	case "includes":
		str, _ := val.(string)
		return ref + " LIKE " + s.param("%"+escapeLike(str)+"%"), nil
	case "includesInsensitive":
		str, _ := val.(string)
		return ref + " ILIKE " + s.param("%"+escapeLike(str)+"%"), nil
	case "startsWithInsensitive":
		str, _ := val.(string)
		return ref + " ILIKE " + s.param(escapeLike(str)+"%"), nil
	case "endsWithInsensitive":
		str, _ := val.(string)
		return ref + " ILIKE " + s.param("%"+escapeLike(str)), nil
	case "equalToInsensitive":
		return "lower(" + ref + ") = lower(" + s.param(val) + "::text)", nil
	case "contains":
		if col.PGType == "jsonb" || col.PGType == "json" {
			return ref + " @> " + s.param(toJSONParam(val)) + "::jsonb", nil
		}
		return ref + " @> " + s.listParam(col, val), nil
	case "containedBy":
		if col.PGType == "jsonb" || col.PGType == "json" {
			return ref + " <@ " + s.param(toJSONParam(val)) + "::jsonb", nil
		}
		return ref + " <@ " + s.listParam(col, val), nil
	case "overlaps":
		return ref + " && " + s.listParam(col, val), nil
	case "containsKey":
		return ref + " ? " + s.param(val), nil
	case "pathExists":
		return ref + " @? " + s.param(val) + "::jsonpath", nil
	case "pathMatch":
		return ref + " @@ " + s.param(val) + "::jsonpath", nil
	}
	if _, ok := ci.Op(op); ok {
		return s.vocabOp(ci, column, op, val)
	}
	return "", errUser("unknown filter operator %q", op)
}

// comparison is what a value is compared for, which decides whether its type
// has a usable operator; see textTypes.
type comparison int

const (
	// equality is equalTo, in, contains and the like, and condition.
	equality comparison = iota
	// ordering is lessThan and the like.
	ordering
	// sorting is orderBy, its cursors and distinctOn.
	sorting
)

// textTypes are the built-in types (json aside) that PostgreSQL cannot sort,
// which are sorted by their text form. The fields say whether they are also
// compared by it: for equality, where PostgreSQL has no = or one that compares
// sizes (the area of a box or circle, the number of points of a path), and for
// ordering, where it has no <. Arrays always are, since comparing them takes
// the element type's sort order.
var textTypes = map[string]struct{ equality, ordering bool }{
	"xml": {true, true}, "point": {true, true}, "polygon": {true, true}, "jsonpath": {true, true},
	"refcursor": {true, true}, "pg_snapshot": {true, true}, "txid_snapshot": {true, true},
	"box": {equality: true}, "circle": {equality: true}, "path": {equality: true}, "lseg": {},
	"line": {ordering: true}, "aclitem": {ordering: true}, "cid": {ordering: true}, "xid": {ordering: true},
}

// noUnequalTypes are the built-in types with an = but no <> operator, whose
// negations are written as NOT over the operator they negate.
var noUnequalTypes = map[string]bool{"line": true, "aclitem": true, "cid": true}

// negations maps the operators that use <> to those they negate.
var negations = map[string]string{"notEqualTo": "equalTo", "notIn": "in"}

// likeTypes are the types the text operators apply to as they are. Values of
// any other type are matched by their text form.
var likeTypes = map[string]bool{
	"text": true, "varchar": true, "bpchar": true, "name": true, "char": true, "bytea": true,
}

// comparesAsText reports whether values of col's type are compared by their
// text form for c; see textTypes.
func comparesAsText(col *introspect.Column, c comparison) bool {
	elem := strings.TrimPrefix(col.PGType, "_")
	t, ok := textTypes[elem]
	if !ok || baseSchema(col) != "pg_catalog" {
		return false
	}
	return c == sorting || elem != col.PGType || c == equality && t.equality || c == ordering && t.ordering
}

// comparisonOperand renders the operand of an equality or ordering operator as
// a parameter expression: a list with the casts of listParam for an array
// column, a single value otherwise. The operand of a type compared by its text
// form is read as the type first, so that its spelling does not matter.
func (s *stmt) comparisonOperand(col *introspect.Column, val any, c comparison) string {
	if col.IsArray {
		return s.listParam(col, val)
	}
	if comparesAsText(col, c) {
		return s.param(val) + `::text::"pg_catalog".` + quoteIdent(col.PGType) + "::text"
	}
	return s.param(s.coerce(col, val))
}

// equalityOperand is comparisonOperand for equality.
func (s *stmt) equalityOperand(col *introspect.Column, val any) string {
	return s.comparisonOperand(col, val, equality)
}

// comparable renders ref, a value of col's type, for the comparison c. json is
// cast to jsonb because it has no equality, ordering, containment or jsonpath
// operators, a domain over an enum to the enum because enum operators do not
// accept the domain, and textTypes to text. Arrays are cast alike.
func (s *stmt) comparable(col *introspect.Column, ref string, c comparison) string {
	base := strings.TrimPrefix(col.PGType, "_")
	typ := ""
	switch {
	case base == "json":
		typ = "jsonb"
	case comparesAsText(col, c):
		typ = "text"
	case col.Domain != "" && s.c.Built.Catalog.Enum(baseSchema(col), base) != nil:
		typ = quoteIdent(baseSchema(col)) + "." + quoteIdent(base)
	default:
		return ref
	}
	if col.PGType != base {
		typ += "[]"
	}
	return ref + "::" + typ
}

// sortColumn renders the named column of the row of t at alias for sorting;
// see comparable.
func (s *stmt) sortColumn(t *introspect.Table, name, alias string) string {
	ref := alias + "." + quoteIdent(name)
	if c := t.Column(name); c != nil {
		return s.comparable(c, ref, sorting)
	}
	return ref
}

func escapeLike(v string) string {
	v = strings.ReplaceAll(v, `\`, `\\`)
	v = strings.ReplaceAll(v, `%`, `\%`)
	return strings.ReplaceAll(v, `_`, `\_`)
}

// coerce converts a GraphQL input value into a driver-friendly parameter for
// the given column: enum names map to their PostgreSQL labels, JSON values
// are re-encoded as text for jsonb params, base64 becomes bytea's hex form.
func (s *stmt) coerce(col *introspect.Column, v any) any {
	s.checkBytea(col, v)
	return coerceInput(s.c.Built, col, v)
}

// checkBytea records an error for a bytea value, or an element of a bytea
// list, that byteaText cannot read.
func (s *stmt) checkBytea(col *introspect.Column, v any) {
	if col == nil || strings.TrimPrefix(col.PGType, "_") != "bytea" {
		return
	}
	list, ok := v.([]any)
	if !ok {
		list = []any{v}
	}
	for _, item := range list {
		if str, ok := item.(string); ok {
			if _, ok := byteaText(str); !ok {
				s.fail(errUser(`binary value must be base64, or hex starting with \x`))
			}
		}
	}
}

// byteaText converts a binary input value, base64 or hex starting with \x, to
// bytea's hex text form. ok is false, and v returned as it is, for any other
// text.
func byteaText(v string) (text string, ok bool) {
	if digits, isHex := strings.CutPrefix(v, `\x`); isHex {
		_, err := hex.DecodeString(digits)
		return v, err == nil
	}
	raw, err := base64.StdEncoding.DecodeString(v)
	if err != nil {
		return v, false
	}
	return `\x` + hex.EncodeToString(raw), true
}

// enumTypeFor returns the GraphQL enum type name for a column whose (element)
// type is an enum — a real pg enum type, or a table-backed @enum reference
// (Column.EnumRef). The "_" prefix is stripped so array columns resolve to the
// same enum as their scalar counterpart.
func enumTypeFor(built *schema.Built, col *introspect.Column) (string, bool) {
	if col == nil {
		return "", false
	}
	key := col.EnumRef
	if key == "" {
		base := strings.TrimPrefix(col.PGType, "_")
		if built.Catalog.Enum(baseSchema(col), base) == nil {
			return "", false
		}
		key = baseSchema(col) + "." + base
	}
	name, ok := built.EnumTypeForPG[key]
	return name, ok
}

func coerceInput(built *schema.Built, col *introspect.Column, v any) any {
	if col == nil || v == nil {
		return v
	}
	if col.IsArray {
		if list, ok := v.([]any); ok {
			return coerceInputSlice(built, col, list)
		}
	}
	base := strings.TrimPrefix(col.PGType, "_")
	if enumType, ok := enumTypeFor(built, col); ok {
		if name, ok := v.(string); ok {
			if vals, ok := built.EnumValues[enumType]; ok {
				if pg, ok := vals[name]; ok {
					return pg
				}
			}
		}
		return v
	}
	switch base {
	case "json", "jsonb":
		return toJSONParam(v)
	case "bytea":
		if str, ok := v.(string); ok {
			text, _ := byteaText(str)
			return text
		}
	}
	return v
}

// listParam renders a list-valued input ([X!] for in/notIn/array ops) as a
// parameter expression. Lists targeting an enum element type are passed as
// text[] and cast to the enum array type in SQL: PostgreSQL would otherwise
// describe the parameter with the enum-array OID, for which pgx has no encode
// plan for a Go slice (scalar enum params work because strings fall back to
// the text format). The operands of a type that comparable casts are cast
// alike.
func (s *stmt) listParam(col *introspect.Column, val any) string {
	cast := s.arrayCast(col)
	switch {
	case col.PGType == "_json":
		cast = "::jsonb[]"
	case comparesAsText(col, equality):
		cast = `::text[]::"pg_catalog".` + quoteIdent(strings.TrimPrefix(col.PGType, "_")) + "[]::text[]"
	}
	return s.castList(s.coerceList(col, val), cast)
}

// arrayCast returns the cast suffix that a list parameter for an array of
// col's (element) type needs because the driver cannot encode it for the array
// type itself, or "".
func (s *stmt) arrayCast(col *introspect.Column) string {
	if cast, ok := domainArrayCast(s.c.Built, col); ok {
		return cast
	}
	if cast, ok := enumArrayCast(s.c.Built, col); ok {
		return cast
	}
	if cast, ok := s.contribArrayCast(col); ok {
		return cast
	}
	return driverArrayCast(col)
}

// castList binds the list v as one parameter followed by cast. The numbers of
// a list that travels as text[] are written out, which the driver does not do.
func (s *stmt) castList(v any, cast string) string {
	list, ok := v.([]any)
	if !ok || !strings.HasPrefix(cast, "::text[]") {
		return s.param(v) + cast
	}
	texts := make([]any, len(list))
	for i, item := range list {
		switch n := item.(type) {
		case int64:
			texts[i] = strconv.FormatInt(n, 10)
		case float64:
			texts[i] = strconv.FormatFloat(n, 'f', -1, 64)
		default:
			texts[i] = item
		}
	}
	return s.param(texts) + cast
}

// driverTypes are the types the driver encodes lists for.
var driverTypes = pgtype.NewMap()

// driverKnows reports whether the driver can encode a list for the array type
// of the type elem in schema.
func driverKnows(schema, elem string) bool {
	_, ok := driverTypes.TypeForName("_" + elem)
	return ok && schema == "pg_catalog"
}

// driverArrayCast returns the "::text[]::<schema>.<type>[]" cast suffix for a
// list of col's (element) type when the driver cannot encode one (money,
// timetz, types of unknown extensions), and "" otherwise.
func driverArrayCast(col *introspect.Column) string {
	schema, elem := baseSchema(col), strings.TrimPrefix(col.PGType, "_")
	if schema == "" || driverKnows(schema, elem) {
		return ""
	}
	return "::text[]::" + quoteIdent(schema) + "." + quoteIdent(elem) + "[]"
}

// contribArrayCast returns the "::text[]::<array type>" cast suffix for an
// array of a contrib-owned element type that has no vocabulary of its own
// (int4range[], hstore[], citext[], ...): its values travel in their text
// form, as text[], since the driver cannot encode them for the array type
// and text converts to these types only by explicit cast.
func (s *stmt) contribArrayCast(col *introspect.Column) (string, bool) {
	if !col.IsArray || s.contrib(col).Owned() {
		return "", false
	}
	elem := *col
	elem.IsArray = false
	elem.PGType = strings.TrimPrefix(col.PGType, "_")
	if !s.contrib(&elem).Owned() {
		return "", false
	}
	return "::text[]::" + quoteIdent(baseSchema(col)) + "." + quoteIdent(col.PGType), true
}

// enumArrayCast returns the "::text[]::<schema>.<enum>[]" cast suffix for
// columns whose element type is an enum, or ok=false otherwise. The cast
// depends only on the column's type, never on input values, preserving the
// SQL-text-is-a-pure-function-of-query-shape invariant.
func enumArrayCast(built *schema.Built, col *introspect.Column) (string, bool) {
	base := strings.TrimPrefix(col.PGType, "_")
	if built.Catalog.Enum(baseSchema(col), base) == nil {
		return "", false
	}
	return "::text[]::" + quoteIdent(baseSchema(col)) + "." + quoteIdent(base) + "[]", true
}

// domainArrayCast returns the "::<base>[]::<domain>[]" cast suffix for a
// list value of a column whose element type is a domain over a built-in
// type, or "::<base array>::<domain>" for a domain over a built-in array
// type, and ok=false otherwise. The driver cannot encode a list for a
// domain's type, whose OID it does not know, so the value travels as the
// built-in array type, which it can, or as text[] when it cannot (see
// driverArrayCast).
func domainArrayCast(built *schema.Built, col *introspect.Column) (string, bool) {
	d := built.Catalog.DomainByRef(col.Domain)
	if d == nil || d.BaseTypeSchema != "pg_catalog" {
		return "", false
	}
	domain := quoteIdent(d.Schema) + "." + quoteIdent(d.Name)
	via := ""
	if !driverKnows(d.BaseTypeSchema, strings.TrimPrefix(d.BaseType, "_")) {
		via = "::text[]"
	}
	if d.IsArrayBase {
		return via + "::" + quoteIdent(d.BaseTypeSchema) + "." + quoteIdent(d.BaseType) + "::" + domain, true
	}
	return via + "::" + quoteIdent(d.BaseTypeSchema) + "." + quoteIdent("_"+d.BaseType) + "::" + domain + "[]", true
}

// baseSchema is the schema of col's PGType: BaseTypeSchema, which differs
// from TypeSchema for a domain (or an array of one) defined in another
// schema than its base type, or TypeSchema when it is unknown.
func baseSchema(col *introspect.Column) string {
	if col.BaseTypeSchema != "" {
		return col.BaseTypeSchema
	}
	return col.TypeSchema
}

// coerceList coerces a list-valued input ([X!] for in/notIn/array ops).
func (s *stmt) coerceList(col *introspect.Column, v any) any {
	list, ok := v.([]any)
	if !ok {
		return v
	}
	return s.coerceSlice(col, list)
}

func (s *stmt) coerceSlice(col *introspect.Column, list []any) []any {
	s.checkBytea(col, list)
	return coerceInputSlice(s.c.Built, col, list)
}

func coerceInputSlice(built *schema.Built, col *introspect.Column, list []any) []any {
	elem := *col
	elem.IsArray = false
	out := make([]any, len(list))
	for i, item := range list {
		out[i] = coerceInput(built, &elem, item)
	}
	return out
}

// valueExpr renders an input value as a SQL parameter expression for the
// given column; composite columns are populated from a jsonb parameter.
func (s *stmt) valueExpr(col *introspect.Column, v any) string {
	if comp := s.compositeFor(col); comp != nil && v != nil {
		return s.compositeParam(comp, col, v)
	}
	if postgis.FlavourOf(col.PGType).Spatial() && v != nil {
		expr, err := s.spatialValueExpr(col, v)
		if err != nil {
			// valueExpr has no error return; record it so compilation fails
			// with the user-facing message instead of emitting bad SQL.
			s.fail(err)
			return "NULL"
		}
		return expr
	}
	if ci := s.contrib(col); ci.Owned() && v != nil {
		expr, err := s.contribValue(ci, v)
		if err != nil {
			s.fail(err)
			return "NULL"
		}
		return expr
	}
	return s.columnParam(col, v)
}

// columnParam renders an input value as one coerced parameter, cast when it
// is a list the driver cannot encode for the array type itself (see
// arrayCast).
func (s *stmt) columnParam(col *introspect.Column, v any) string {
	if col == nil || !col.IsArray || v == nil {
		return s.param(s.coerce(col, v))
	}
	return s.castList(s.coerce(col, v), s.arrayCast(col))
}

// compositeParam renders a composite (or composite-array) input value as a
// jsonb parameter populated into the PostgreSQL composite type. The whole
// value collapses into a single parameter, keeping the SQL text independent
// of the input's field set beyond the column list.
func (s *stmt) compositeParam(comp *introspect.Composite, col *introspect.Column, v any) string {
	typeRef := quoteIdent(comp.Schema) + "." + quoteIdent(comp.Name)
	if col.IsArray {
		list, _ := v.([]any)
		out := make([]any, len(list))
		for i, item := range list {
			out[i] = s.compositeValue(comp, item)
		}
		elem := s.alias("e")
		return fmt.Sprintf("coalesce((SELECT array_agg(jsonb_populate_record(NULL::%s, NULLIF(%s.v, 'null')) ORDER BY %s.o) FROM jsonb_array_elements(%s::jsonb) WITH ORDINALITY AS %s(v, o)), ARRAY[]::%s[])",
			typeRef, elem, elem, s.param(toJSONParam(out)), elem, typeRef)
	}
	return fmt.Sprintf("jsonb_populate_record(NULL::%s, %s::jsonb)", typeRef, s.param(toJSONParam(s.compositeValue(comp, v))))
}

// compositeValue maps a GraphQL composite input object to a jsonb-encodable
// map keyed by PostgreSQL attribute names, coercing attribute values.
func (s *stmt) compositeValue(comp *introspect.Composite, v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	inputName, ok := s.c.Built.CompositeInputForPG[comp.Schema+"."+comp.Name]
	if !ok {
		inputName = s.c.Built.RowInputForPG[comp.Schema+"."+comp.Name]
	}
	binding := s.c.Built.InputColumns[inputName]
	out := map[string]any{}
	for name, val := range m {
		attrName, ok := binding[name]
		if !ok {
			continue
		}
		var attr *introspect.Column
		for _, f := range comp.Fields {
			if f.Name == attrName {
				attr = f
				break
			}
		}
		if attr == nil {
			continue
		}
		out[attrName] = s.compositeFieldValue(attr, val)
	}
	return out
}

// compositeFieldValue coerces one composite attribute value for embedding in
// the jsonb parameter fed to jsonb_populate_record.
func (s *stmt) compositeFieldValue(c *introspect.Column, v any) any {
	if v == nil {
		return nil
	}
	if comp := s.compositeFor(c); comp != nil {
		if c.IsArray {
			if list, ok := v.([]any); ok {
				out := make([]any, len(list))
				for i, item := range list {
					out[i] = s.compositeValue(comp, item)
				}
				return out
			}
			return v
		}
		return s.compositeValue(comp, v)
	}
	base := strings.TrimPrefix(c.PGType, "_")
	if base == "json" || base == "jsonb" {
		return v // keep the raw value: coerce would double-encode it as text
	}
	if ci := s.contrib(c); ci.Owned() {
		lit, err := contribLiteral(ci, v)
		if err != nil {
			s.fail(err)
		}
		return lit
	}
	return s.coerce(c, v)
}

// toJSONParam renders any GraphQL value as JSON text (jsonb parameter).
func toJSONParam(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "null"
	}
	return string(b)
}
