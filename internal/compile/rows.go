package compile

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/vektah/gqlparser/v2/ast"

	"github.com/suprbdev/pdbcore/introspect"
	"github.com/suprbdev/pdbcore/postgis"
	"github.com/suprbdev/pdbq/internal/schema"
)

// jsonBuildObjectChunk keeps each json_build_object call under PostgreSQL's
// 100-argument limit; wider selections are spliced together (see
// JSONObject).
const jsonBuildObjectChunk = 40 // pairs (80 args)

// evalOnce ends a subquery that names an expression for several references.
// PostgreSQL otherwise pulls the subquery up and copies the expression to
// each of them; it never pulls up a subquery with an OFFSET, and drops the
// zero one from the plan.
const evalOnce = " OFFSET 0"

// rowJSON compiles a selection set over a table into a json expression plus
// the LEFT JOIN LATERAL clauses it needs against `alias`.
func (s *stmt) rowJSON(t *introspect.Table, sel ast.SelectionSet, alias string, depth int) (string, []string, error) {
	return s.rowJSONAs(s.c.Built.TypeForTable[t.Schema+"."+t.Name], sel, alias, depth)
}

// rowJSONAs is rowJSON for the row object type typeName, which may also be a
// function's generated record type: its fields are bound to columns of the
// row source like a table's.
func (s *stmt) rowJSONAs(typeName string, sel ast.SelectionSet, alias string, depth int) (string, []string, error) {
	if depth > s.maxDepth {
		return "", nil, errDepth(s.maxDepth)
	}
	fields := s.expandFor(sel, typeName)
	if len(fields) == 0 {
		// Validation guarantees a non-empty selection set, so this only
		// happens when @skip/@include or non-matching fragments removed every
		// field — per spec the result is an empty object, not an error.
		return "'{}'::json", nil, nil
	}
	var pairs []string // key expr, value expr alternating
	var laterals []string
	for _, f := range fields {
		key := quoteLiteral(f.Alias)
		if f.Name == "__typename" {
			pairs = append(pairs, key, quoteLiteral(typeName)+"::text")
			continue
		}
		meta := s.fieldMeta(typeName, f.Name)
		if meta == nil {
			return "", nil, fmt.Errorf("compile: no metadata for %s.%s", typeName, f.Name)
		}
		switch meta.Kind {
		case schema.KindColumn:
			if comp := s.valueComposite(meta.Column); comp != nil {
				expr, err := s.compositeJSON(alias+"."+quoteIdent(meta.Column.Name), comp, meta.Column.IsArray, f.SelectionSet, depth+1)
				if err != nil {
					return "", nil, err
				}
				pairs = append(pairs, key, expr)
				continue
			}
			if postgis.IsSpatial(meta.Column.PGType) && !meta.Column.IsArray {
				// Projection arguments apply before GeoJSON encoding.
				expr, err := s.spatialFieldSQL(alias, meta.Column, f, typeName, depth+1)
				if err != nil {
					return "", nil, err
				}
				pairs = append(pairs, key, expr)
				continue
			}
			if expr, ok := s.contribJSON(alias+"."+quoteIdent(meta.Column.Name), meta.Column, f.SelectionSet); ok {
				pairs = append(pairs, key, expr)
				continue
			}
			pairs = append(pairs, key, s.columnJSON(alias, meta.Column))
		case schema.KindFullTextRank:
			ref := alias + "." + quoteIdent(meta.Column.Name)
			pairs = append(pairs, key, s.rankMarker(rankRef{key: ref, render: ref}))
		case schema.KindFullTextHeadline:
			expr, err := s.headlineMarker(meta, f, alias)
			if err != nil {
				return "", nil, err
			}
			pairs = append(pairs, key, expr)
		case schema.KindScore:
			expr, err := s.scoreSQL(meta, f, alias)
			if err != nil {
				return "", nil, err
			}
			pairs = append(pairs, key, expr)
		case schema.KindContribAccessor:
			expr, err := s.contribAccessorSQL(meta, alias)
			if err != nil {
				return "", nil, err
			}
			pairs = append(pairs, key, expr)
		case schema.KindContribDerived:
			expr, err := s.contribDerivedSQL(meta, f, alias)
			if err != nil {
				return "", nil, err
			}
			pairs = append(pairs, key, expr)
		case schema.KindSpatialDerived:
			suffix, _ := meta.Nested["suffix"].(string)
			expr, err := s.spatialDerivedSQL(alias, meta.Column, suffix)
			if err != nil {
				return "", nil, err
			}
			pairs = append(pairs, key, expr)
		case schema.KindRasterAccessor:
			suffix, _ := meta.Nested["suffix"].(string)
			expr, err := s.rasterAccessorSQL(alias, meta.Column, suffix)
			if err != nil {
				return "", nil, err
			}
			pairs = append(pairs, key, expr)
		case schema.KindRasterValue:
			expr, err := s.rasterValueSQL(alias, meta.Column, f)
			if err != nil {
				return "", nil, err
			}
			pairs = append(pairs, key, expr)
		case schema.KindRasterSummaryStats:
			expr, err := s.rasterSummaryStatsSQL(alias, meta.Column, f, f.Definition.Type.Name())
			if err != nil {
				return "", nil, err
			}
			pairs = append(pairs, key, expr)
		case schema.KindNodeID:
			pairs = append(pairs, key, nodeIDSQL(typeName, meta.Table, alias))
		case schema.KindPlaceholder:
			pairs = append(pairs, key, "NULL::json")
		case schema.KindComputed:
			expr, err := s.computedJSON(meta, f, alias, depth+1)
			if err != nil {
				return "", nil, err
			}
			pairs = append(pairs, key, expr)
		case schema.KindRelationForward:
			expr, lat, err := s.forwardRelation(meta, f, alias, depth+1)
			if err != nil {
				return "", nil, err
			}
			pairs = append(pairs, key, expr)
			laterals = append(laterals, lat)
		case schema.KindRelationBackward:
			expr, lat, err := s.backwardRelation(meta, f, alias, depth+1)
			if err != nil {
				return "", nil, err
			}
			pairs = append(pairs, key, expr)
			laterals = append(laterals, lat)
		default:
			return "", nil, fmt.Errorf("compile: field %s.%s (kind %s) is not selectable here", typeName, f.Name, meta.Kind)
		}
	}
	return buildJSONObject(pairs), laterals, nil
}

// JSONObject renders a json object constructor over alternating key and
// value expressions (key1, value1, key2, value2, ...), keeping the keys in
// the order given. Response objects are built as json rather than jsonb:
// json_build_object only concatenates the text of its values, where
// jsonb_build_object converts each nested value into the binary jsonb form,
// and jsonb also reorders keys. CompileHook plugins that emit response
// objects use this rather than naming the SQL function.
//
// No pairs yield '{}'::json. More pairs than one call accepts are split
// into several json_build_object calls whose text is spliced into a single
// object, since json has no object concatenation operator.
func JSONObject(pairs ...string) string {
	return buildJSONObject(pairs)
}

func buildJSONObject(pairs []string) string {
	if len(pairs) == 0 {
		return "'{}'::json"
	}
	var chunks []string
	for i := 0; i < len(pairs); i += jsonBuildObjectChunk * 2 {
		end := min(i+jsonBuildObjectChunk*2, len(pairs))
		chunks = append(chunks, "json_build_object("+strings.Join(pairs[i:end], ", ")+")")
	}
	if len(chunks) == 1 {
		return chunks[0]
	}
	parts := make([]string, len(chunks))
	for i, c := range chunks {
		switch i {
		case 0:
			parts[i] = "left(" + c + "::text, -1)"
		case len(chunks) - 1:
			parts[i] = "substr(" + c + "::text, 2)"
		default:
			parts[i] = "substr(left(" + c + "::text, -1), 2)"
		}
	}
	return "(" + strings.Join(parts, " || ', ' || ") + ")::json"
}

// numberedCol names the i-th (0-based) inner scan column with prefix base:
// base itself, then base2, base3, ...
func numberedCol(base string, i int) string {
	if i == 0 {
		return base
	}
	return base + strconv.Itoa(i+1)
}

// columnJSON renders a column value for inclusion in the JSON response.
func (s *stmt) columnJSON(alias string, c *introspect.Column) string {
	ref := alias + "." + quoteIdent(c.Name)
	if c.IsArray {
		if f := postgis.FlavourOf(c.PGType); f.Spatial() {
			// to_json on a geometry[] would emit WKB hex strings; map each
			// element through ST_AsGeoJSON instead.
			return s.spatialArrayJSON(ref)
		}
		if expr, ok := s.enumArrayJSON(ref, c); ok {
			return expr
		}
		return arrayJSON(ref, c)
	}
	return s.exprJSON(ref, c)
}

// arrayJSON renders an array value as a JSON array. Arrays of json elements
// go through jsonb, like scalar json values in exprJSON.
func arrayJSON(ref string, c *introspect.Column) string {
	if strings.TrimPrefix(c.PGType, "_") == "json" {
		return "to_jsonb(" + ref + ")"
	}
	return "to_json(" + ref + ")"
}

// spatialArrayJSON renders a geometry/geography array as a JSON array of
// GeoJSON objects, preserving element order and NULL-ness of the array itself.
func (s *stmt) spatialArrayJSON(ref string) string {
	elem := s.alias("g")
	return fmt.Sprintf("CASE WHEN %s IS NULL THEN NULL ELSE (SELECT coalesce(json_agg(%s ORDER BY %s.o), '[]'::json) FROM (SELECT generate_subscripts(%s, 1) AS o) AS %s) END",
		ref, postgis.OutputSQL("("+ref+")["+elem+".o]", postgis.Output{JSON: true}), elem, ref, elem)
}

// exprJSON renders a scalar value expression for inclusion in the JSON
// response, applying representation fixes: 64-bit and arbitrary-precision
// numbers are serialized as strings (BigInt/BigFloat scalars), bytea as
// base64, enum labels map back to their GraphQL enum value names, and json
// values are converted to jsonb, which drops duplicate keys.
func (s *stmt) exprJSON(ref string, c *introspect.Column) string {
	if expr, ok := s.enumCase(ref, c); ok {
		return expr
	}
	if postgis.FlavourOf(c.PGType).Spatial() {
		// PostGIS values render as WKB hex by default; the GeoJSON scalar
		// contract is a real JSON object.
		return postgis.OutputSQL(ref, postgis.Output{JSON: true})
	}
	switch c.PGType {
	case "int8", "numeric", "money":
		return "(" + ref + ")::text"
	case "bytea":
		return "encode(" + ref + ", 'base64')"
	case "json":
		return "(" + ref + ")::jsonb"
	default:
		return ref
	}
}

// rowParamSQL renders alias's row as an explicit ROW(...)::table value, which
// works over any row source — a table scan, a function row source, or a
// mutation RETURNING CTE (whose whole-row variable is an anonymous record).
// Referencing every column here is what forces the mutation RETURNING list to
// include the whole row when a computed field is selected — the function takes
// the full row type, so this is inherent, not an over-projection.
func rowParamSQL(t *introspect.Table, alias string) string {
	cols := make([]string, len(t.Columns))
	for i, c := range t.Columns {
		cols[i] = alias + "." + quoteIdent(c.Name)
	}
	return "ROW(" + strings.Join(cols, ", ") + ")::" + tableRef(t)
}

// computedCallSQL renders a computed-column function called on the current row
// alone: filter and order positions have no GraphQL arguments to map, so any
// further argument takes its default.
func computedCallSQL(fn *introspect.Function, t *introspect.Table, alias string) string {
	return quoteIdent(fn.Schema) + "." + quoteIdent(fn.Name) + "(" + rowParamSQL(t, alias) + ")"
}

// compositeFor resolves a column to its catalog composite type, or nil.
func (s *stmt) compositeFor(c *introspect.Column) *introspect.Composite {
	if c == nil {
		return nil
	}
	return s.c.Built.Catalog.Composite(schema.ValueType(c))
}

// valueComposite resolves the composite an output value of column type c
// renders through: its catalog composite type, or for a table's row type
// with a row value object type (schema.Builder.RowValueType) the table
// viewed as a composite of its columns. nil otherwise.
func (s *stmt) valueComposite(c *introspect.Column) *introspect.Composite {
	if comp := s.compositeFor(c); comp != nil {
		return comp
	}
	t := schema.RowTable(s.c.Built.Catalog, c)
	if t == nil {
		return nil
	}
	if _, ok := s.c.Built.CompositeTypeForPG[t.Schema+"."+t.Name]; !ok {
		return nil
	}
	return &introspect.Composite{Schema: t.Schema, Name: t.Name, Fields: t.Columns}
}

// compositeJSON compiles a selection set over a composite-typed value into a
// json expression. ref is a raw composite (or composite-array) value; NULL
// detection uses the text representation because `row IS NULL` is also true
// for a row whose attributes are all NULL.
func (s *stmt) compositeJSON(ref string, comp *introspect.Composite, isArray bool, sel ast.SelectionSet, depth int) (string, error) {
	if depth > s.maxDepth {
		return "", errDepth(s.maxDepth)
	}
	typeName := s.c.Built.CompositeTypeForPG[comp.Schema+"."+comp.Name]
	if isArray {
		// unnest(composite[]) in FROM expands the composite into columns, so
		// index the array by subscript instead to keep each element whole.
		elem := s.alias("e")
		inner, err := s.compositeJSON("("+ref+")["+elem+".o]", comp, false, sel, depth)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("CASE WHEN %s IS NULL THEN NULL ELSE (SELECT coalesce(json_agg(%s ORDER BY %s.o), '[]'::json) FROM (SELECT generate_subscripts(%s, 1) AS o) AS %s) END",
			ref, inner, elem, ref, elem), nil
	}
	fields := s.expandFor(sel, typeName)
	if len(fields) == 0 {
		// Every field removed by @skip/@include: empty object per spec.
		return fmt.Sprintf("CASE WHEN (%s)::text IS NULL THEN NULL ELSE '{}'::json END", ref), nil
	}
	var pairs []string
	for _, f := range fields {
		key := quoteLiteral(f.Alias)
		if f.Name == "__typename" {
			pairs = append(pairs, key, quoteLiteral(typeName)+"::text")
			continue
		}
		meta := s.fieldMeta(typeName, f.Name)
		if meta != nil && meta.Kind == schema.KindPlaceholder {
			pairs = append(pairs, key, "NULL::json")
			continue
		}
		if meta != nil && meta.Kind == schema.KindRelationForward {
			expr, err := s.compositeRelation(meta, f, ref, depth+1)
			if err != nil {
				return "", err
			}
			pairs = append(pairs, key, expr)
			continue
		}
		if meta == nil || meta.Kind != schema.KindCompositeField {
			return "", fmt.Errorf("compile: no metadata for %s.%s", typeName, f.Name)
		}
		attr := "(" + ref + ")." + quoteIdent(meta.Column.Name)
		var expr string
		if nested := s.valueComposite(meta.Column); nested != nil {
			var err error
			expr, err = s.compositeJSON(attr, nested, meta.Column.IsArray, f.SelectionSet, depth+1)
			if err != nil {
				return "", err
			}
		} else if gt, ok := s.typedGeometry(typeName, f.Name); ok && postgis.IsSpatial(meta.Column.PGType) && !meta.Column.IsArray {
			var err error
			expr, err = s.typedGeometrySQL(attr, gt, f.SelectionSet, depth+1)
			if err != nil {
				return "", err
			}
		} else if cexpr, ok := s.contribJSON(attr, meta.Column, f.SelectionSet); ok {
			expr = cexpr
		} else if meta.Column.IsArray {
			if mapped, ok := s.enumArrayJSON(attr, meta.Column); ok {
				expr = mapped
			} else {
				expr = arrayJSON(attr, meta.Column)
			}
		} else {
			expr = s.exprJSON(attr, meta.Column)
		}
		pairs = append(pairs, key, expr)
	}
	return fmt.Sprintf("CASE WHEN (%s)::text IS NULL THEN NULL ELSE %s END", ref, buildJSONObject(pairs)), nil
}

// enumCase maps a pg enum value back to its GraphQL enum value name with a
// CASE expression (NULL falls through automatically). The column's element
// type is what matters, so an enum array resolves the same mapping; callers
// handling arrays use enumArrayJSON instead.
func (s *stmt) enumCase(ref string, c *introspect.Column) (string, bool) {
	values, ok := s.enumValuesFor(c)
	if !ok {
		return "", false
	}
	var b strings.Builder
	b.WriteString("CASE " + ref)
	for _, name := range sortedFilterKeys(anyMap(values)) {
		fmt.Fprintf(&b, " WHEN %s THEN %s", quoteLiteral(values[name]), quoteLiteral(name))
	}
	b.WriteString(" END")
	return b.String(), true
}

// enumValuesFor returns the GraphQL-value-name -> pg-value map for a column
// whose (element) type is an enum — native or table-backed (Column.EnumRef).
func (s *stmt) enumValuesFor(c *introspect.Column) (map[string]string, bool) {
	enumType, ok := enumTypeFor(s.c.Built, c)
	if !ok {
		return nil, false
	}
	values := s.c.Built.EnumValues[enumType]
	if len(values) == 0 {
		return nil, false
	}
	return values, true
}

// enumArrayJSON renders an enum array as a JSON array of GraphQL enum value
// names. to_json would emit the raw lowercase pg labels, which do not match
// the enum values the schema declares for the field ([Mood!]), so each element
// goes through the same CASE mapping the scalar path uses. Element order and
// the NULL-ness of the array itself are preserved.
func (s *stmt) enumArrayJSON(ref string, c *introspect.Column) (string, bool) {
	if _, ok := s.enumValuesFor(c); !ok {
		return "", false
	}
	elem := s.alias("m")
	mapped, _ := s.enumCase("("+ref+")["+elem+".o]", c)
	return fmt.Sprintf("CASE WHEN %s IS NULL THEN NULL ELSE (SELECT coalesce(json_agg(%s ORDER BY %s.o), '[]'::json) FROM (SELECT generate_subscripts(%s, 1) AS o) AS %s) END",
		ref, mapped, elem, ref, elem), true
}

func anyMap(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// fkJoinSQL renders the join predicate of fk (see
// [introspect.ForeignKey.JoinPairs]) between the referencing row at
// childAlias and the referenced row at parentAlias. refFirst puts the
// referenced side on the left of each operator; both operators (= and &&)
// are commutative, so it only fixes the rendered text. Equality on extension
// types (citext, hstore, ltree) uses their schema-qualified operator.
func (s *stmt) fkJoinSQL(fk *introspect.ForeignKey, childAlias, parentAlias string, refFirst bool) string {
	pairs := fk.JoinPairs()
	ref := s.c.Built.Catalog.Table(fk.RefSchema, fk.RefTable)
	conds := make([]string, len(pairs))
	for i, p := range pairs {
		child := childAlias + "." + quoteIdent(p.Column)
		parent := parentAlias + "." + quoteIdent(p.RefColumn)
		op := string(p.Op)
		if p.Op == introspect.JoinEqual && ref != nil {
			op = s.contrib(ref.Column(p.RefColumn)).Operator(op)
		}
		if refFirst {
			conds[i] = parent + " " + op + " " + child
		} else {
			conds[i] = child + " " + op + " " + parent
		}
	}
	return strings.Join(conds, " AND ")
}

// forwardRelation compiles a many-to-one field: one lateral join fetching the
// referenced row's JSON. A foreign key that may reference several rows (a
// PERIOD key) compiles to a connection over them instead.
func (s *stmt) forwardRelation(meta *schema.FieldMeta, f *ast.Field, parentAlias string, depth int) (string, string, error) {
	ref := meta.Table
	if !meta.FK.ReferencesOne() {
		return s.relationRows(meta, f, s.fkJoinSQL(meta.FK, parentAlias, "%%ALIAS%%", true), depth)
	}
	return s.relationRow(ref, f, func(alias string) string {
		return s.fkJoinSQL(meta.FK, parentAlias, alias, true)
	}, depth)
}

// relationRow compiles a to-one relation over t as a lateral join fetching
// the related row's JSON; join renders the predicate correlating the row at
// the given alias to the current row.
func (s *stmt) relationRow(t *introspect.Table, f *ast.Field, join func(alias string) string, depth int) (string, string, error) {
	body, err := s.relationRowSelect(t, f, join, depth)
	if err != nil {
		return "", "", err
	}
	latAlias := s.alias("l")
	return latAlias + ".data", fmt.Sprintf("LEFT JOIN LATERAL (\n%s\n) AS %s ON true", indent(body), latAlias), nil
}

// relationRowSelect renders the query of a to-one relation (see relationRow),
// yielding the related row's JSON or no row.
func (s *stmt) relationRowSelect(t *introspect.Table, f *ast.Field, join func(alias string) string, depth int) (string, error) {
	alias := s.alias("t")
	jsonExpr, laterals, err := s.rowJSON(t, f.SelectionSet, alias, depth)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("SELECT %s AS data\nFROM %s AS %s%s\nWHERE %s\nLIMIT 1",
		jsonExpr, s.sourceRef(t, alias), alias, joinLaterals(laterals), join(alias)), nil
}

// compositeRelation compiles a relation from the composite value ref to the
// row it references. It is a scalar subquery rather than a lateral join
// because the value may be an array element or a nested attribute, which no
// FROM item of the enclosing query names.
func (s *stmt) compositeRelation(meta *schema.FieldMeta, f *ast.Field, ref string, depth int) (string, error) {
	body, err := s.relationRowSelect(meta.Table, f, func(alias string) string {
		return s.fkJoinSQL(meta.FK, "("+ref+")", alias, true)
	}, depth)
	if err != nil {
		return "", err
	}
	return "(\n" + indent(body) + "\n)", nil
}

// compositeReadsTables reports whether sel, a selection on a value of comp,
// follows a relation of comp or of a composite nested in it.
func (s *stmt) compositeReadsTables(comp *introspect.Composite, sel ast.SelectionSet) bool {
	typeName := s.c.Built.CompositeTypeForPG[comp.Schema+"."+comp.Name]
	for _, f := range s.expandFor(sel, typeName) {
		m := s.fieldMeta(typeName, f.Name)
		if m == nil {
			continue
		}
		if m.Kind == schema.KindRelationForward {
			return true
		}
		if nested := s.valueComposite(m.Column); nested != nil && s.compositeReadsTables(nested, f.SelectionSet) {
			return true
		}
	}
	return false
}

// backwardRelation compiles a one-to-many field as a nested connection or
// list: a lateral join whose subquery aggregates the child rows' JSON. A
// relation to at most one row (meta.Single) compiles to that row's object.
func (s *stmt) backwardRelation(meta *schema.FieldMeta, f *ast.Field, parentAlias string, depth int) (string, string, error) {
	if meta.Single {
		return s.relationRow(meta.Table, f, func(alias string) string {
			return s.fkJoinSQL(meta.FK, alias, parentAlias, false)
		}, depth)
	}
	return s.relationRows(meta, f, s.fkJoinSQL(meta.FK, "%%ALIAS%%", parentAlias, false), depth)
}

// relationRows compiles a to-many relation over meta.Table as a lateral join
// whose subquery aggregates the JSON of the connection, or of the plain list
// (meta.List); cond correlates the table's rows (the %%ALIAS%% placeholder)
// to the current row.
func (s *stmt) relationRows(meta *schema.FieldMeta, f *ast.Field, cond string, depth int) (string, string, error) {
	var body string
	var err error
	if meta.List {
		body, err = s.listJSON(meta.Table, f, cond, depth)
	} else {
		body, err = s.connectionJSON(rowSource{table: meta.Table}, f, cond, depth)
	}
	if err != nil {
		return "", "", err
	}
	latAlias := s.alias("l")
	lat := fmt.Sprintf("LEFT JOIN LATERAL (\n%s\n) AS %s ON true", indent(body), latAlias)
	return latAlias + ".data", lat, nil
}

// connectionQuery compiles a root Relay connection field.
func (s *stmt) connectionQuery(meta *schema.FieldMeta, f *ast.Field) (string, error) {
	return s.connectionJSON(rowSource{table: meta.Table}, f, "", 1)
}

// pageScan is the paginated scan of a connection or plain list.
type pageScan struct {
	src   rowSource
	alias string
	plan  pagePlan
	// lookAhead reads one row more than the plan's limit, to tell whether
	// rows follow the page. The caller drops that row, whose cols may be
	// NULL.
	lookAhead bool
	distinct  []string
	terms     []orderTerm
	// cols and laterals compile the selection of a row at alias; costly
	// asks not to run them for the look-ahead row, which is worth the extra
	// subquery only when they do more than read columns (costlySelection).
	cols, laterals []string
	costly         bool
}

// cut reports whether the page is cut in a subquery of its own before cols
// and laterals run: when the scan would otherwise run them for rows that are
// not returned (those OFFSET or DISTINCT ON skips, the look-ahead row and,
// for laterals, every row the sort reads).
func (p pageScan) cut() bool {
	return len(p.laterals) > 0 || len(p.cols) > 0 &&
		(p.plan.hasOffset || len(p.distinct) > 0 || p.lookAhead && p.costly)
}

// scanPage renders p as a SELECT of its cols plus __rn, the position of the
// row, counted from 1 before OFFSET applies (after it with distinct set).
// f supplies the filter and condition arguments, and conds renders further
// conditions. offset is the bound offset, "0" without one.
func (s *stmt) scanPage(p pageScan, f *ast.Field, conds func() (string, error)) (sql, offset string, err error) {
	t, alias := p.src.table, p.alias
	// __rn must number rows in the emitted order, so the window carries the
	// same ORDER BY as the scan: a bare OVER () is evaluated below the sort
	// node and would follow plan-dependent scan order instead.
	//
	// Under DISTINCT ON the window still numbers pre-distinct rows, leaving
	// gaps; renumber numbers the survivors, so the scan emits __rn0.
	rnName := "__rn"
	if len(p.distinct) > 0 {
		rnName = "__rn0"
	}
	rn := "row_number() OVER () AS " + rnName
	if o := s.renderOrder(t, p.terms, alias, p.plan.reversed); o != "" {
		rn = "row_number() OVER (" + strings.TrimPrefix(o, "\n") + ") AS " + rnName
	}
	cond, err := conds()
	if err != nil {
		return "", "", err
	}
	where, err := s.whereClause(t, f, alias, cond)
	if err != nil {
		return "", "", err
	}
	order := s.renderOrder(t, p.terms, alias, p.plan.reversed)
	limit, last := "", ""
	if n := p.plan.limit; n >= 0 {
		last = strconv.Itoa(n)
		if p.lookAhead {
			n++
		}
		limit = "\nLIMIT " + strconv.Itoa(n)
	}
	pageOffset, offset := "", "0"
	if p.plan.hasOffset {
		offset = s.param(p.plan.offset) + "::bigint"
		pageOffset = "\nOFFSET " + offset
		if last != "" && len(p.distinct) == 0 {
			last = "(" + last + " + " + offset + ")"
		}
	}
	distinct := ""
	if len(p.distinct) > 0 {
		refs := make([]string, len(p.distinct))
		for i, c := range p.distinct {
			refs[i] = s.comparableColumn(p.src.table, c, alias)
		}
		distinct = "DISTINCT ON (" + strings.Join(refs, ", ") + ") "
	}
	renumber := func(sql string) string {
		if distinct == "" {
			return sql
		}
		w := s.alias("d")
		return fmt.Sprintf("SELECT %s.*, row_number() OVER (ORDER BY %s.__rn0) AS __rn\nFROM (\n%s\n) AS %s",
			w, w, indent(sql), w)
	}
	if p.cut() {
		var refs []string
		for _, c := range s.pageColumns(t, alias, strings.Join(p.cols, ", ")+joinLaterals(p.laterals)) {
			refs = append(refs, alias+"."+quoteIdent(c))
		}
		page := renumber(fmt.Sprintf("SELECT %s%s\nFROM %s AS %s%s%s%s%s",
			distinct, strings.Join(append(refs, rn), ", "), s.from(p.src, alias), alias, where, order, limit, pageOffset))
		cols, laterals := p.cols, p.laterals
		if p.lookAhead && p.costly && last != "" {
			cols, laterals = s.pageRowsOnly(cols, laterals, alias+".__rn <= "+last)
		}
		sql = fmt.Sprintf("SELECT %s\nFROM (\n%s\n) AS %s%s",
			strings.Join(append(slices.Clone(cols), alias+".__rn"), ", "), indent(page), alias, joinLaterals(laterals))
	} else {
		sql = renumber(fmt.Sprintf("SELECT %s%s\nFROM %s AS %s%s%s%s%s%s",
			distinct, strings.Join(append(p.cols, rn), ", "), s.from(p.src, alias), alias,
			joinLaterals(p.laterals), where, order, limit, pageOffset))
	}
	return sql, offset, nil
}

// pageRowsOnly wraps the select list cols and its laterals into one lateral
// that computes them only for the rows cond, a condition on the outer row,
// holds for; the others get NULLs. The condition does not depend on the
// lateral's own rows, so PostgreSQL checks it before running any of them,
// provided the subquery is not pulled up into the join (see evalOnce).
func (s *stmt) pageRowsOnly(cols, laterals []string, cond string) (outerCols, outerLaterals []string) {
	from := ""
	if len(laterals) > 0 {
		from = "\nFROM (SELECT) AS " + s.alias("o") + joinLaterals(laterals)
	}
	v := s.alias("v")
	body := "SELECT " + strings.Join(cols, ", ") + from + "\nWHERE " + cond + evalOnce
	return []string{v + ".*"}, []string{fmt.Sprintf("LEFT JOIN LATERAL (\n%s\n) AS %s ON true", indent(body), v)}
}

// costlySelection reports whether computing sel, a selection on the row
// object type typeName, for one row more is worth avoiding at the price of a
// subquery per row (see pageRowsOnly). Reading columns, of the row or of the
// single row a relation leads to, is not; GeoJSON is, except for points.
func (s *stmt) costlySelection(typeName string, sel ast.SelectionSet) bool {
	for _, f := range s.expandFor(sel, typeName) {
		if f.Name == "__typename" {
			continue
		}
		m := s.fieldMeta(typeName, f.Name)
		if m == nil {
			return true
		}
		switch m.Kind {
		case schema.KindNodeID, schema.KindPlaceholder:
		case schema.KindColumn:
			c, comp := m.Column, s.valueComposite(m.Column)
			if postgis.IsSpatial(c.PGType) && (c.Spatial == nil || c.Spatial.Subtype != introspect.SpatialPoint || c.IsArray) ||
				comp != nil && s.compositeReadsTables(comp, f.SelectionSet) {
				return true
			}
		case schema.KindRelationForward:
			if !m.FK.ReferencesOne() || s.costlySelection(s.c.Built.TypeForTable[m.Table.Schema+"."+m.Table.Name], f.SelectionSet) {
				return true
			}
		default:
			return true
		}
	}
	return false
}

// connectionJSON compiles a Relay connection selection into a complete
// one-row SELECT: nodes/edges from one paginated subquery, totalCount and
// pageInfo derived alongside. extraCond correlates child connections to a
// parent row via the %%ALIAS%% placeholder (replaced per row source).
//
// Two pagination modes:
//   - keyset (tables with a PK): cursors are nodeIds; after/before become
//     anchor-row lexicographic predicates; when the selection asks for
//     hasNext/hasPreviousPage in the paging direction the scan fetches
//     limit+1 rows, so it is exact; `last` reverses the scan and the outer
//     aggregates re-reverse.
//   - offset (PK-less tables, or legacy "o:<n>" cursors): the original
//     row_number()+OFFSET shapes.
//
// Fields are computed only for the rows returned: unless the scan reads no
// others (see pageScan.cut), the page is cut in a subquery reading only the
// columns the selection needs, and fields and relation laterals run on its
// rows. LIMIT is a literal, which lets PostgreSQL reuse a generic plan for
// the prepared statement.
//
// A function's rows (src.call) always page by offset, in the function's
// order, and tell whether rows follow like keyset pages instead of counting
// them all for pageInfo.
func (s *stmt) connectionJSON(src rowSource, f *ast.Field, extraCond string, depth int) (string, error) {
	t := src.table
	typeName := s.c.Built.TypeForTable[t.Schema+"."+t.Name]
	connType := typeName + "Connection"
	plan, err := s.planPage(t, f, typeName)
	if err != nil {
		return "", err
	}
	dcols, err := s.distinctCols(f)
	if err != nil {
		return "", err
	}
	if len(dcols) > 0 {
		// DISTINCT ON changes row identity, so keyset cursors over base rows
		// no longer address result rows: force plain offset pagination.
		if plan.hasAfter && plan.predKeyset || plan.hasBefore || plan.reversed {
			return "", errUser("distinctOn supports only first/offset pagination")
		}
		plan.emitKeyset = false
		plan.predKeyset = false
	}

	if src.call != "" {
		if plan.predKeyset && plan.hasAfter {
			return "", errCursor("cursor is not one of field %s", f.Name)
		}
		plan.emitKeyset = false
		plan.predKeyset = false
	}
	probe := plan.predKeyset || src.call != ""

	fields := s.expandFor(f.SelectionSet, connType)
	separate, err := s.windowConnection(src, f, fields, &plan, extraCond, depth)
	if err != nil {
		return "", err
	}
	var nodesFields, edgeNodeFields, rowsFields []*ast.Field
	rowCols := map[*ast.Field]string{}
	edgeSubs := map[*ast.Field][]*ast.Field{}
	pageInfoSubs := map[*ast.Field][]*ast.Field{}
	wantTotal, wantEdges, wantPageInfo, lookAhead := false, false, false, false
	for _, sub := range fields {
		if _, ok := separate[sub]; ok {
			continue
		}
		switch sub.Name {
		case "nodes":
			rowCols[sub] = numberedCol("ndata", len(nodesFields))
			nodesFields = append(nodesFields, sub)
		case "edges":
			wantEdges = true
			edgeSubs[sub] = s.expandFor(sub.SelectionSet, typeName+"Edge")
			for _, ef := range edgeSubs[sub] {
				if ef.Name == "node" {
					rowCols[ef] = numberedCol("edata", len(edgeNodeFields))
					edgeNodeFields = append(edgeNodeFields, ef)
				}
			}
		case "totalCount":
			wantTotal = true
		case "pageInfo":
			wantPageInfo = true
			pageInfoSubs[sub] = s.expandFor(sub.SelectionSet, "PageInfo")
			for _, pf := range pageInfoSubs[sub] {
				if pf.Name == "hasNextPage" && !plan.reversed || pf.Name == "hasPreviousPage" && plan.reversed {
					lookAhead = probe && plan.limit >= 0
				}
			}
		default:
			if overRows(s.fieldMeta(connType, sub.Name)) {
				rowsFields = append(rowsFields, sub)
			}
		}
	}
	if len(rowsFields) > 0 && len(dcols) > 0 {
		name := "aggregates"
		if f := rowsFields[0]; s.fieldMeta(connType, f.Name).Kind == schema.KindConnectionField {
			name = f.Name
		}
		return "", errUser("%s cannot be combined with distinctOn", name)
	}

	// ---- inner paginated scan ----
	alias := s.alias("t")
	s.scoreList(alias, f)
	selectCols := []string{}
	var innerLaterals []string
	costly := false
	for _, rf := range append(append([]*ast.Field{}, nodesFields...), edgeNodeFields...) {
		jsonExpr, laterals, err := s.rowJSON(t, rf.SelectionSet, alias, depth)
		if err != nil {
			return "", err
		}
		selectCols = append(selectCols, jsonExpr+" AS "+rowCols[rf])
		innerLaterals = append(innerLaterals, laterals...)
		costly = costly || s.costlySelection(typeName, rf.SelectionSet)
	}
	if plan.emitKeyset && (wantEdges || wantPageInfo) {
		selectCols = append(selectCols, nodeIDSQL(typeName, t, alias)+" AS __cursor")
	}
	var terms []orderTerm
	if src.call == "" {
		terms = reorderForDistinct(s.orderTerms(t, f, alias), dcols)
	}
	inner, offsetExpr, err := s.scanPage(pageScan{
		src: src, alias: alias, plan: plan, lookAhead: lookAhead, distinct: dcols,
		terms: terms, cols: selectCols, laterals: innerLaterals, costly: costly,
	}, f, func() (string, error) {
		conds := []string{}
		if extraCond != "" {
			conds = append(conds, strings.ReplaceAll(extraCond, "%%ALIAS%%", alias))
		}
		if plan.predKeyset && plan.hasAfter {
			vals, err := s.anchorVals(t, terms, plan.afterKeys)
			if err != nil {
				return "", err
			}
			conds = append(conds, s.keysetPredicate(alias, vals, terms, t, false))
		}
		if plan.predKeyset && plan.hasBefore {
			vals, err := s.anchorVals(t, terms, plan.beforeKeys)
			if err != nil {
				return "", err
			}
			conds = append(conds, s.keysetPredicate(alias, vals, terms, t, true))
		}
		return strings.Join(conds, " AND "), nil
	})
	if err != nil {
		return "", err
	}

	sub := s.alias("s")

	// ---- outer aggregation ----
	aggOrder := fmt.Sprintf(" ORDER BY %s.__rn ASC", sub)
	if plan.reversed {
		aggOrder = fmt.Sprintf(" ORDER BY %s.__rn DESC", sub)
	}
	aggFilter, trimParam := "", ""
	if lookAhead {
		// __rn numbers rows in the ordered scan BEFORE OFFSET trims, so rows
		// surviving `LIMIT limit+1 OFFSET offset` carry __rn in
		// [offset+1, offset+limit+1] — the trim threshold is offset+limit.
		trimParam = s.param(plan.offset + plan.limit)
		aggFilter = fmt.Sprintf(" FILTER (WHERE %s.__rn <= %s)", sub, trimParam)
	}
	agg := func(expr string) string {
		return fmt.Sprintf("coalesce(json_agg(%s%s)%s, '[]'::json)", expr, aggOrder, aggFilter)
	}
	cursorOffset := ""
	if len(dcols) > 0 && plan.hasOffset {
		cursorOffset = offsetExpr
	}
	cursorExpr := encodeCursorSQL(sub+".__rn", cursorOffset)
	if plan.emitKeyset {
		cursorExpr = sub + ".__cursor"
	}

	countSQL := ""
	if wantTotal || (wantPageInfo && !probe) {
		countAlias := s.alias("c")
		countExtra := ""
		if extraCond != "" {
			countExtra = strings.ReplaceAll(extraCond, "%%ALIAS%%", countAlias)
		}
		countWhere, err := s.whereClause(t, f, countAlias, countExtra)
		if err != nil {
			return "", err
		}
		if len(dcols) > 0 {
			// count(DISTINCT ...) would skip an all-NULL group that DISTINCT ON
			// keeps, so count over a DISTINCT subquery instead.
			refs := make([]string, len(dcols))
			for i, c := range dcols {
				refs[i] = s.comparableColumn(t, c, countAlias)
			}
			countSQL = fmt.Sprintf("(SELECT count(*) FROM (SELECT DISTINCT %s FROM %s AS %s%s) AS %s)",
				strings.Join(refs, ", "), s.from(src, countAlias), countAlias, countWhere, s.alias("c"))
		} else {
			countSQL = fmt.Sprintf("(SELECT count(*) FROM %s AS %s%s)", s.from(src, countAlias), countAlias, countWhere)
		}
	}

	hasNext, hasPrev := "", ""
	if wantPageInfo {
		boolLit := func(b bool) string {
			if b {
				return "true"
			}
			return "false"
		}
		if probe {
			// Exact in the paging direction (limit+1 fetch, when selected);
			// the opposite side falls back to what the supplied cursors imply.
			// count(*) counts post-OFFSET fetched rows (max limit+1), while
			// the shared trim placeholder holds offset+limit — add the offset
			// to the count so the comparison stays `fetched > limit`.
			countExpr := "count(*)"
			if plan.hasOffset {
				countExpr = fmt.Sprintf("(count(*) + %s)", offsetExpr)
			}
			hasNext, hasPrev = boolLit(plan.hasBefore), offsetPrev(plan, offsetExpr)
			if lookAhead {
				more := fmt.Sprintf("(%s > %s)", countExpr, trimParam)
				if plan.reversed {
					hasPrev = more
				} else {
					hasNext = more
				}
			}
		} else {
			hasNext = fmt.Sprintf("(%s > %s + count(%s.__rn))", countSQL, offsetExpr, sub)
			hasPrev = offsetPrev(plan, offsetExpr)
		}
	}

	var pairs []string
	for _, cf := range fields {
		key := quoteLiteral(cf.Alias)
		if expr, ok := separate[cf]; ok {
			pairs = append(pairs, key, expr)
			continue
		}
		switch cf.Name {
		case "nodes":
			pairs = append(pairs, key, agg(sub+"."+rowCols[cf]))
		case "edges":
			var edgePairs []string
			for _, ef := range edgeSubs[cf] {
				switch ef.Name {
				case "cursor":
					edgePairs = append(edgePairs, quoteLiteral(ef.Alias), cursorExpr)
				case "node":
					edgePairs = append(edgePairs, quoteLiteral(ef.Alias), sub+"."+rowCols[ef])
				case "__typename":
					edgePairs = append(edgePairs, quoteLiteral(ef.Alias), quoteLiteral(typeName+"Edge")+"::text")
				}
			}
			pairs = append(pairs, key, agg(buildJSONObject(edgePairs)))
		case "totalCount":
			pairs = append(pairs, key, countSQL+"::int")
		case "pageInfo":
			var piPairs []string
			for _, pf := range pageInfoSubs[cf] {
				switch pf.Name {
				case "hasNextPage":
					piPairs = append(piPairs, quoteLiteral(pf.Alias), hasNext)
				case "hasPreviousPage":
					piPairs = append(piPairs, quoteLiteral(pf.Alias), hasPrev)
				case "startCursor":
					piPairs = append(piPairs, quoteLiteral(pf.Alias),
						fmt.Sprintf("(json_agg(%s%s)%s)->0", cursorExpr, aggOrder, aggFilter))
				case "endCursor":
					piPairs = append(piPairs, quoteLiteral(pf.Alias),
						fmt.Sprintf("(json_agg(%s%s)%s)->-1", cursorExpr, aggOrder, aggFilter))
				case "__typename":
					piPairs = append(piPairs, quoteLiteral(pf.Alias), "'PageInfo'::text")
				}
			}
			pairs = append(pairs, key, buildJSONObject(piPairs))
		case "__typename":
			pairs = append(pairs, key, quoteLiteral(connType)+"::text")
		default:
			if !slices.Contains(rowsFields, cf) {
				continue
			}
			expr, err := s.connectionField(src, f, cf, s.fieldMeta(connType, cf.Name), extraCond, depth+1)
			if err != nil {
				return "", err
			}
			pairs = append(pairs, key, expr)
		}
	}

	// GROUP BY () (the empty grouping set) guarantees exactly one result row
	// even when the page subquery is empty — a totalCount-only selection has
	// no aggregate calls, and without it an empty page would compile to zero
	// rows and surface as JSON null instead of a connection object.
	return fmt.Sprintf("SELECT %s AS data\nFROM (\n%s\n) AS %s\nGROUP BY ()", buildJSONObject(pairs), indent(inner), sub), nil
}

// pageColumns returns, in table order, the columns of t that sql reads
// through alias, counting the column behind each pending rank marker in sql.
func (s *stmt) pageColumns(t *introspect.Table, alias, sql string) []string {
	for i, r := range s.rankRefs {
		if strings.Contains(sql, rankMarkerText(i)) {
			sql += "\n" + r.render
		}
	}
	return referencedColumns(t, sql, []string{alias})
}

// offsetPrev renders hasPreviousPage for a forward page: true after a
// cursor, otherwise whether the bound offset (offsetExpr) skipped any rows.
func offsetPrev(plan pagePlan, offsetExpr string) string {
	switch {
	case plan.hasAfter:
		return "true"
	case plan.hasOffset:
		return "(" + offsetExpr + " > 0)"
	default:
		return "false"
	}
}

func quoteLiteral(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}
