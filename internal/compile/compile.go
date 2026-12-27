// Package compile turns one validated GraphQL root field into exactly one
// parameterized SQL statement, PostGraphile-style: nested selections become
// json_build_object trees, relations become LEFT JOIN LATERAL subqueries,
// lists become json_agg — so the database returns the response JSON directly
// and there is no N+1 problem to paper over.
package compile

import (
	"context"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/vektah/gqlparser/v2/ast"

	pgcontrib "github.com/suprbdev/pdbcore/contrib"
	"github.com/suprbdev/pdbcore/introspect"
	"github.com/suprbdev/pdbcore/postgis"
	"github.com/suprbdev/pdbq/internal/schema"
)

// Statement is a single executable SQL statement. The statement always
// returns a single row with a single json column named "data" (possibly
// zero rows for missed single-row lookups).
type Statement struct {
	SQL  string
	Args []any
	// ReturnsRow is false when zero rows means null (single lookups).
	Mutation bool
	// Streamed lists the ids of the StreamWindow fields whose window the
	// statement applied.
	Streamed []int
	// CutAt, when positive, is the page size the statement cut the lists
	// of set-returning functions at. A list that had more rows ends with
	// one extra item, CutMark, which is not part of the response.
	CutAt int
	// Then, when set, is a second statement to run after this one in the
	// same transaction; its data is the field's value, and this
	// statement's data is only its input. Then.SQL reads that data value
	// (json) as $1, so its own parameters, Then.Args, start at $2. A
	// custom mutation whose payload reads tables compiles to such a pair,
	// so that the payload sees what the function wrote.
	Then *Statement
}

// Request is one root field to compile.
type Request struct {
	Field     *ast.Field
	Fragments ast.FragmentDefinitionList
	Vars      map[string]any
	Built     *schema.Built
	MaxDepth  int
	// MaxPageSize is the largest accepted first/last (larger is rejected)
	// and the default page size when neither is given. Values <= 0 fall back
	// to defaultMaxPageSize.
	MaxPageSize int
}

// Func compiles a request; CompileHook plugins wrap it middleware-style.
type Func func(ctx context.Context, req *Request) (*Statement, error)

// Compiler compiles GraphQL fields against a built schema.
type Compiler struct {
	Built *schema.Built

	// contribCache memoizes contrib type resolution per column type (see
	// stmt.contrib).
	contribCache sync.Map
}

func New(built *schema.Built) *Compiler { return &Compiler{Built: built} }

// defaultMaxPageSize backstops the page-size cap when the request does not
// carry one, so no compile path can ever emit an unbounded scan.
const defaultMaxPageSize = 100

// Compile is the base Func.
func (c *Compiler) Compile(ctx context.Context, req *Request) (*Statement, error) {
	s := &stmt{c: c, req: req, maxDepth: req.MaxDepth, maxPageSize: req.MaxPageSize}
	if s.maxDepth <= 0 {
		s.maxDepth = 50
	}
	if s.maxPageSize <= 0 {
		s.maxPageSize = defaultMaxPageSize
	}
	meta := c.fieldMeta(rootTypeName(req), req.Field.Name)
	if meta == nil {
		return nil, fmt.Errorf("compile: no metadata for field %q", req.Field.Name)
	}
	var sql string
	var err error
	switch meta.Kind {
	case schema.KindCreate, schema.KindUpdate, schema.KindDelete, schema.KindUpsert,
		schema.KindCreateMany, schema.KindUpdateMany, schema.KindDeleteMany:
		sql, err = s.mutation(meta, req.Field)
	default:
		sql, err = s.rootField(meta, req.Field)
	}
	if err != nil {
		return nil, err
	}
	// Helpers that render SQL without an error return (valueExpr and the
	// spatial builders it calls) park failures on the statement; surface them
	// here so a bad value never reaches the database.
	if err := s.err(); err != nil {
		return nil, err
	}
	if sql, err = s.resolveRanks(sql); err != nil {
		return nil, err
	}
	return &Statement{
		SQL:      sql,
		Args:     s.args,
		Then:     s.then,
		Streamed: s.streamed,
		CutAt:    s.cutAt(),
		Mutation: meta.Kind == schema.KindCreate || meta.Kind == schema.KindUpdate ||
			meta.Kind == schema.KindDelete || meta.Kind == schema.KindUpsert ||
			meta.Kind == schema.KindCreateMany || meta.Kind == schema.KindUpdateMany ||
			meta.Kind == schema.KindDeleteMany,
	}, nil
}

// rootField compiles a root field other than a table mutation: a query
// field, or a function (a mutation when volatile). A mutation payload's
// query field compiles its selections through it too.
func (s *stmt) rootField(meta *schema.FieldMeta, f *ast.Field) (string, error) {
	switch meta.Kind {
	case schema.KindRowByKey:
		return s.rowByKey(meta, f)
	case schema.KindListQuery:
		return s.listQuery(meta, f)
	case schema.KindConnectionQuery:
		return s.connectionQuery(meta, f)
	case schema.KindFunction:
		return s.function(meta, f)
	case schema.KindNode:
		return s.nodeQuery(f)
	case schema.KindSynthetic:
		return "SELECT NULL::json AS data", nil
	}
	return "", fmt.Errorf("compile: unsupported root field kind %q", meta.Kind)
}

func rootTypeName(req *Request) string {
	if req.Field.ObjectDefinition != nil {
		return req.Field.ObjectDefinition.Name
	}
	return "Query"
}

// stmt carries per-statement state: the parameter list and an alias counter.
type stmt struct {
	c           *Compiler
	req         *Request
	args        []any
	aliasN      int
	maxDepth    int
	maxPageSize int
	// overrides remaps "schema.table" to an alternate row source (e.g. a
	// CTE holding rows inserted earlier in the same statement, which a
	// plain table scan could not see within one snapshot).
	overrides map[string]string
	// repeating holds the aliases of the aggregated rows that come from a
	// function call, which may return a row more than once.
	repeating map[string]bool
	// overrideAliases lists, per override row source, the aliases it was
	// read under, so a caller can tell whether the override was used and
	// which of its columns the statement references.
	overrideAliases map[string][]string
	// deferred holds the first error raised from a helper with no error
	// return (valueExpr and friends). Callers surface it via s.err().
	deferred error
	// mutAliases records the aliases the mutation payload reads the __mut CTE
	// under, so the DML's RETURNING list can project only the columns the
	// payload actually references (RETURNING requires SELECT privilege per
	// column — RETURNING * would demand SELECT on every column and break
	// tables using column-level grants).
	mutAliases []string
	// ranks holds the first full-text match compiled per filtered column
	// reference, and rankRefs the rank expressions waiting for them (see
	// rankMarker).
	ranks    map[string]rankSource
	rankRefs []rankRef
	// scoreLists maps the alias of a list's row scan to the list field
	// whose near: argument the score fields of those rows measure against.
	scoreLists map[string]*ast.Field
	// then is the Then statement of the compiled field (functionMutation).
	then *Statement
	// streamed lists the StreamWindow ids applied so far.
	streamed []int
	// cuts is set once a list was compiled with a CutMark (setPage).
	cuts bool
	// rankScope is set while compiling the conjunctive top level of a list
	// field's filter (the root object and nested and lists), the only
	// place a full-text match can rank rows: matches under or, not or a
	// relation filter do not hold for every returned row.
	rankScope bool
}

// fail records an error from a rendering helper that cannot return one. The
// first error wins; compilation aborts before the statement is executed.
func (s *stmt) fail(err error) {
	if s.deferred == nil {
		s.deferred = err
	}
}

// cutAt is the statement's CutAt.
func (s *stmt) cutAt() int {
	if !s.cuts {
		return 0
	}
	return s.maxPageSize
}

// err returns the first deferred rendering error, if any.
func (s *stmt) err() error { return s.deferred }

// sourceRef resolves the SQL row source for a table read under alias,
// honouring overrides.
func (s *stmt) sourceRef(t *introspect.Table, alias string) string {
	if ov, ok := s.overrides[t.Schema+"."+t.Name]; ok {
		if s.overrideAliases == nil {
			s.overrideAliases = map[string][]string{}
		}
		s.overrideAliases[ov] = append(s.overrideAliases[ov], alias)
		return ov
	}
	return tableRef(t)
}

// param appends a value and returns its placeholder.
func (s *stmt) param(v any) string {
	s.args = append(s.args, v)
	return "$" + strconv.Itoa(len(s.args))
}

func (s *stmt) alias(prefix string) string {
	s.aliasN++
	return fmt.Sprintf("__%s_%d", prefix, s.aliasN)
}

func (s *stmt) fieldMeta(typeName, fieldName string) *schema.FieldMeta {
	return s.c.fieldMeta(typeName, fieldName)
}

func (c *Compiler) fieldMeta(typeName, fieldName string) *schema.FieldMeta {
	if m, ok := c.Built.Meta[typeName]; ok {
		return m[fieldName]
	}
	return nil
}

func quoteIdent(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

func tableRef(t *introspect.Table) string {
	return quoteIdent(t.Schema) + "." + quoteIdent(t.Name)
}

// argValue resolves a field argument to a Go value (nil if absent).
func (s *stmt) argValue(f *ast.Field, name string) (any, bool) {
	arg := f.Arguments.ForName(name)
	if arg == nil {
		return nil, false
	}
	v, err := arg.Value.Value(s.req.Vars)
	if err != nil || v == nil {
		return nil, false
	}
	return v, true
}

// expandFor resolves fragment spreads and inline fragments to a flat field
// list, keeping only fragments whose type condition matches typeName (either
// exactly or via an interface typeName implements, e.g. `... on Node`),
// dropping selections excluded by @skip/@include, and merging fields that
// share a response key (see mergeFields).
func (s *stmt) expandFor(sel ast.SelectionSet, typeName string) []*ast.Field {
	return mergeFields(s.collectFields(sel, typeName))
}

// collectFields is expandFor without the merge step.
func (s *stmt) collectFields(sel ast.SelectionSet, typeName string) []*ast.Field {
	var out []*ast.Field
	for _, item := range sel {
		switch v := item.(type) {
		case *ast.Field:
			if SkipByDirectives(v.Directives, s.req.Vars) {
				continue
			}
			out = append(out, v)
		case *ast.InlineFragment:
			if SkipByDirectives(v.Directives, s.req.Vars) {
				continue
			}
			if s.fragmentApplies(v.TypeCondition, typeName) {
				out = append(out, s.collectFields(v.SelectionSet, typeName)...)
			}
		case *ast.FragmentSpread:
			if SkipByDirectives(v.Directives, s.req.Vars) {
				continue
			}
			if def := s.req.Fragments.ForName(v.Name); def != nil && s.fragmentApplies(def.TypeCondition, typeName) {
				out = append(out, s.collectFields(def.SelectionSet, typeName)...)
			}
		}
	}
	return out
}

// mergeFields collapses fields sharing a response key into the first of them,
// concatenating their sub-selections, as GraphQL field merging requires:
// `location { x } location { y }`, or the same relation selected through two
// fragments, must yield one key holding both selections rather than two
// json_build_object pairs that would both reach the response. Validation
// guarantees that such fields have the same name and arguments.
func mergeFields(fields []*ast.Field) []*ast.Field {
	var out []*ast.Field
	index := map[string]int{}
	var copied map[int]bool
	for _, f := range fields {
		i, ok := index[f.Alias]
		if !ok {
			index[f.Alias] = len(out)
			out = append(out, f)
			continue
		}
		if len(f.SelectionSet) == 0 {
			continue
		}
		if !copied[i] {
			merged := *out[i]
			merged.SelectionSet = append(ast.SelectionSet{}, out[i].SelectionSet...)
			out[i] = &merged
			if copied == nil {
				copied = map[int]bool{}
			}
			copied[i] = true
		}
		out[i].SelectionSet = append(out[i].SelectionSet, f.SelectionSet...)
		if d := f.Directives.ForName(windowDirective); d != nil && out[i].Directives.ForName(windowDirective) == nil {
			out[i].Directives = append(ast.DirectiveList{d}, out[i].Directives...)
		}
	}
	return out
}

func (s *stmt) fragmentApplies(cond, typeName string) bool {
	if cond == "" || cond == typeName {
		return true
	}
	def := s.c.Built.Schema.Types[typeName]
	if def == nil {
		return false
	}
	for _, iface := range def.Interfaces {
		if iface == cond {
			return true
		}
	}
	return false
}

// ---- root shapes ----

func (s *stmt) rowByKey(meta *schema.FieldMeta, f *ast.Field) (string, error) {
	t := meta.Table
	alias := s.alias("t")
	jsonExpr, laterals, err := s.rowJSON(t, f.SelectionSet, alias, 1)
	if err != nil {
		return "", err
	}
	var conds []string
	if meta.NodeID {
		v, _ := s.argValue(f, "nodeId")
		conds, err = s.nodeIDConds(t, v, alias)
	} else {
		conds, err = s.keyConds(t, meta.KeyColumns, f, alias)
	}
	if err != nil {
		return "", err
	}
	if meta.PeriodColumn != "" {
		cond, err := s.periodCond(t, meta.PeriodColumn, f, alias)
		if err != nil {
			return "", err
		}
		conds = append(conds, cond)
	}
	return fmt.Sprintf("SELECT %s AS data\nFROM %s AS %s%s\nWHERE %s\nLIMIT 1",
		jsonExpr, s.sourceRef(t, alias), alias, joinLaterals(laterals), strings.Join(conds, " AND ")), nil
}

// keyConds builds `alias."col" = $n` for each key column, reading the
// matching GraphQL argument (argument names are the inflected column names,
// matched positionally against KeyColumns via the field definition order).
func (s *stmt) keyConds(t *introspect.Table, keyCols []string, f *ast.Field, alias string) ([]string, error) {
	if f.Definition == nil || len(f.Definition.Arguments) < len(keyCols) {
		return nil, fmt.Errorf("compile: field %s: missing key argument definitions", f.Name)
	}
	var conds []string
	for i, col := range keyCols {
		argDef := f.Definition.Arguments[i]
		v, ok := s.argValue(f, argDef.Name)
		if !ok {
			return nil, fmt.Errorf("compile: field %s: missing key argument %q", f.Name, argDef.Name)
		}
		c := t.Column(col)
		conds = append(conds, fmt.Sprintf("%s.%s %s %s", alias, quoteIdent(col), s.contrib(c).Operator("="), s.valueExpr(c, v)))
	}
	return conds, nil
}

// periodCond builds `alias."period" @> $n::elem` from the at argument of a
// point-in-time lookup. The cast picks the range-contains-element operator;
// an untyped parameter would resolve to range @> range.
func (s *stmt) periodCond(t *introspect.Table, period string, f *ast.Field, alias string) (string, error) {
	v, ok := s.argValue(f, "at")
	if !ok {
		return "", fmt.Errorf("compile: field %s: missing key argument \"at\"", f.Name)
	}
	elem := schema.RangeElementType(t.Column(period).PGType)
	c := &introspect.Column{Name: period, PGType: elem, TypeSchema: "pg_catalog"}
	return fmt.Sprintf("%s.%s @> %s::%s", alias, quoteIdent(period), s.param(s.coerce(c, v)), elem), nil
}

// listQuery compiles a root plain list field.
func (s *stmt) listQuery(meta *schema.FieldMeta, f *ast.Field) (string, error) {
	return s.listJSON(meta.Table, f, "", 1)
}

// listJSON compiles a plain list over t (schema.FieldMeta.List) into a
// one-row SELECT of the JSON array of its rows: the page a connection with
// the same arguments scans. extraCond correlates the rows to a parent row as
// in connectionJSON. Without first the list holds maxPageSize items, and the
// scan reads one row more to tell whether that cut it.
func (s *stmt) listJSON(t *introspect.Table, f *ast.Field, extraCond string, depth int) (string, error) {
	plan, err := s.planPage(t, f, s.c.Built.TypeForTable[t.Schema+"."+t.Name])
	if err != nil {
		return "", err
	}
	dcols, err := s.distinctCols(f)
	if err != nil {
		return "", err
	}
	_, sized := s.argValue(f, "first")
	cut := !sized
	if w, ok := windowOf(f); ok && plan.emitKeyset && len(dcols) == 0 {
		cut = cut && w.start < plan.limit && w.start+w.count >= plan.limit
		plan.applyWindow(w)
		s.streamed = append(s.streamed, w.id)
	}
	s.cuts = s.cuts || cut

	alias := s.alias("t")
	s.scoreList(alias, f)
	item, laterals, err := s.rowJSON(t, f.SelectionSet, alias, depth)
	if err != nil {
		return "", err
	}
	scan := pageScan{
		src: rowSource{table: t}, alias: alias, plan: plan, lookAhead: cut, distinct: dcols,
		terms: reorderForDistinct(s.orderTerms(t, f, alias), dcols),
		cols:  []string{item + " AS data"}, laterals: laterals,
	}
	page, offset, err := s.scanPage(scan, f, func() (string, error) {
		return strings.ReplaceAll(extraCond, "%%ALIAS%%", alias), nil
	})
	if err != nil {
		return "", err
	}
	sub := s.alias("s")
	item = sub + ".data"
	if cut {
		last := strconv.Itoa(plan.limit)
		if plan.hasOffset && len(dcols) == 0 {
			last = "(" + last + " + " + offset + ")"
		}
		item = cutItem(item, sub+".__rn", last)
	}
	return fmt.Sprintf("SELECT coalesce(json_agg(%s ORDER BY %s.__rn ASC), '[]'::json) AS data\nFROM (\n%s\n) AS %s",
		item, sub, indent(page), sub), nil
}

func (s *stmt) whereClause(t *introspect.Table, f *ast.Field, alias, extraCond string) (string, error) {
	cond, err := s.rowsCond(t, f, alias, extraCond)
	if err != nil || cond == "" {
		return "", err
	}
	return "\nWHERE " + cond, nil
}

// rowsCond renders the condition on rows of t at alias that the filter and
// condition arguments of f and extraCond make up, "" for none.
func (s *stmt) rowsCond(t *introspect.Table, f *ast.Field, alias, extraCond string) (string, error) {
	var conds []string
	if extraCond != "" {
		conds = append(conds, extraCond)
	}
	if fv, ok := s.argValue(f, "filter"); ok {
		filterType := argTypeName(f, "filter")
		s.rankScope = true
		cond, err := s.filterCond(t, filterType, fv, alias)
		s.rankScope = false
		if err != nil {
			return "", err
		}
		if cond != "" {
			conds = append(conds, cond)
		}
	}
	if cv, ok := s.argValue(f, "condition"); ok {
		cond, err := s.conditionCond(t, argTypeName(f, "condition"), cv, alias)
		if err != nil {
			return "", err
		}
		if cond != "" {
			conds = append(conds, cond)
		}
	}
	return strings.Join(conds, " AND "), nil
}

// orderTerm is one resolved ORDER BY column with its direction.
type orderTerm struct {
	col string
	// fn set: order by a computed column (row-type function) instead of col.
	fn *introspect.Function
	// rel set: order by a related table's column (col stays empty; the sort
	// column lives in rel.Column).
	rel *schema.OrderRelation
	// near set: order by spatial distance from this already-parameterized
	// geometry expression to col (postgis plugin).
	near string
	// rank set: order by full-text rank of col against the match on the
	// column reference rankKey (contrib plugin); value is the orderBy value.
	rank    bool
	rankKey string
	value   string
	// expr set: order by this contrib expression of col (pg_trgm
	// similarity, a pgvector, cube or earthdistance distance, an hstore
	// value) from the reference bound to exprArgs (contrib plugin), in its
	// ordering form (Expr.OrderSQL), which keyset anchors share.
	expr     *pgcontrib.Expr
	exprArgs []string
	// acc set: order by this operand-free contrib accessor of col (ltree
	// nlevel, intarray icount; contrib plugin).
	acc  *pgcontrib.Accessor
	desc bool
}

// plain reports whether the term sorts by col itself.
func (t orderTerm) plain() bool {
	return t.fn == nil && t.rel == nil && t.near == "" && !t.rank && t.expr == nil && t.acc == nil
}

// orderTerms maps orderBy enum values to order terms for rows of t read at
// alias, always appending the primary key for a stable order when available.
func (s *stmt) orderTerms(t *introspect.Table, f *ast.Field, alias string) []orderTerm {
	ov, _ := s.argValue(f, "orderBy")
	return s.orderTermsOf(t, f, argTypeName(f, "orderBy"), ov, alias)
}

// orderTermsOf is orderTerms for ov, the value (nil for none) of an argument
// taking the orderBy enum enumName. The filter and near arguments of f give
// the references that rank and distance values sort by.
func (s *stmt) orderTermsOf(t *introspect.Table, f *ast.Field, enumName string, ov any, alias string) []orderTerm {
	var terms []orderTerm
	usedPK := false
	if ov != nil {
		specs := s.c.Built.OrderBy[enumName]
		vals, _ := ov.([]any)
		if len(vals) == 0 {
			if sv, isStr := ov.(string); isStr {
				vals = []any{sv}
			}
		}
		for _, v := range vals {
			name, _ := v.(string)
			if spec, ok := specs[name]; ok {
				if spec.PrimaryKey {
					for _, col := range t.PrimaryKey.Columns {
						terms = append(terms, orderTerm{col: col, desc: spec.Desc})
					}
					usedPK = true
					continue
				}
				if spec.Rank {
					terms = append(terms, orderTerm{
						col: spec.Column, rank: true, rankKey: alias + "." + quoteIdent(spec.Column),
						value: name, desc: spec.Desc,
					})
					continue
				}
				if spec.Contrib != nil {
					term, err := s.contribOrderTerm(t, f, name, spec)
					if err != nil {
						s.fail(err)
						continue
					}
					terms = append(terms, term)
					continue
				}
				if spec.Similarity != "" || spec.Vector != "" {
					term, err := s.exprTerm(t, f, name, spec)
					if err != nil {
						s.fail(err)
						continue
					}
					terms = append(terms, term)
					continue
				}
				near := ""
				if spec.Distance {
					expr, err := s.nearExpr(t, spec.Column, f)
					if err != nil {
						s.fail(err)
						continue
					}
					if expr == "" {
						_, field := s.nearValue(f, spec.Column)
						s.fail(errNoReference("orderBy "+name, field))
						continue
					}
					near = expr
				}
				terms = append(terms, orderTerm{col: spec.Column, fn: spec.Computed, rel: spec.Relation, near: near, desc: spec.Desc})
				if t.PrimaryKey != nil && len(t.PrimaryKey.Columns) == 1 && spec.Column == t.PrimaryKey.Columns[0] {
					usedPK = true
				}
			}
		}
	}
	if t.PrimaryKey != nil && !usedPK {
		for _, col := range t.PrimaryKey.Columns {
			terms = append(terms, orderTerm{col: col})
		}
	}
	return terms
}

// renderOrder renders terms as an ORDER BY clause over t rows at alias;
// reversed flips every direction (backward pagination). Descending terms
// override PostgreSQL's DESC = NULLS FIRST default so NULLs sort last in
// both directions; a reversed scan emits the exact mirror (ASC NULLS FIRST)
// so backward pagination stays a true inverse of the forward order.
func (s *stmt) renderOrder(t *introspect.Table, terms []orderTerm, alias string, reversed bool) string {
	if len(terms) == 0 {
		return ""
	}
	parts := make([]string, len(terms))
	for i, term := range terms {
		dir := " ASC"
		if term.desc != reversed {
			dir = " DESC"
		}
		if term.desc && orderTermNullable(t, term) {
			if reversed {
				dir = " ASC NULLS FIRST"
			} else {
				dir = " DESC NULLS LAST"
			}
		}
		parts[i] = s.orderExprSQL(t, term, alias) + dir
	}
	return "\nORDER BY " + strings.Join(parts, ", ")
}

// orderTermNullable reports whether a term's sort expression can yield NULL:
// computed functions and relational subqueries always can; plain columns
// only when not declared NOT NULL.
func orderTermNullable(t *introspect.Table, term orderTerm) bool {
	if !term.plain() {
		return true
	}
	c := t.Column(term.col)
	return c == nil || !c.NotNull
}

// orderExprSQL renders the sort expression for one term: a column reference,
// the computed function called on the current row, or a correlated scalar
// subquery over a related table.
func (s *stmt) orderExprSQL(t *introspect.Table, term orderTerm, alias string) string {
	if term.near != "" {
		// <-> is the KNN operator: a GiST index answers it directly, which is
		// what makes "nearest N" cheap.
		return postgis.KNNSQL(alias+"."+quoteIdent(term.col), term.near)
	}
	if term.rank {
		return s.rankMarker(rankRef{key: term.rankKey, render: alias + "." + quoteIdent(term.col), order: term.value})
	}
	if term.expr != nil {
		return term.expr.OrderSQL(alias+"."+quoteIdent(term.col), term.exprArgs...)
	}
	if term.acc != nil {
		return term.acc.SQL(alias + "." + quoteIdent(term.col))
	}
	if term.rel != nil {
		return s.relationOrderSQL(term, alias)
	}
	if term.fn != nil {
		return s.comparable(s.fnReturnColumn(term.fn), computedCallSQL(term.fn, t, alias))
	}
	return s.comparableColumn(t, term.col, alias)
}

// relationOrderSQL renders the correlated scalar subquery for a relational
// order term. To-one relations select the sort column off the single
// related row; reverse relations, and forward ones over a PERIOD foreign
// key, aggregate it over the related rows (MIN for ASC terms, MAX for DESC),
// yielding NULL when no related row exists so those rows sort last
// (renderOrder emits NULLS LAST for descending terms); an aggregate binding
// (aggregates plugin) replaces MIN/MAX with its own expression. A column whose
// type has an ordering but no MIN or MAX (see hasMinMax) takes the first
// non-NULL value in the term's direction instead. The inner alias is fixed:
// relational subqueries never nest, so it cannot collide.
func (s *stmt) relationOrderSQL(term orderTerm, alias string) string {
	rel := term.rel
	const sub = "__ro"
	var join string
	if rel.Forward {
		join = s.fkJoinSQL(rel.FK, alias, sub, true)
	} else {
		join = s.fkJoinSQL(rel.FK, sub, alias, false)
	}
	expr, limit := s.comparableColumn(rel.Table, rel.Column, sub), ""
	if rel.Aggregate != nil {
		expr = s.aggregateExpr(rel.Aggregate, sub)
	} else if rel.Single {
		limit = " LIMIT 1"
	} else if !rel.ToOne() && !s.hasMinMax(rel.Table.Column(rel.Column)) {
		dir := "ASC"
		if term.desc {
			dir = "DESC"
		}
		limit = fmt.Sprintf(" AND %s IS NOT NULL ORDER BY %s %s LIMIT 1", expr, expr, dir)
	} else if !rel.ToOne() {
		agg := "MIN"
		if term.desc {
			agg = "MAX"
		}
		expr = agg + "(" + expr + ")"
	}
	return fmt.Sprintf("(SELECT %s FROM %s AS %s WHERE %s%s)",
		expr, s.sourceRef(rel.Table, sub), sub, join, limit)
}

// minMaxTypes are the ordered base types with core MIN and MAX aggregates in
// every supported PostgreSQL version.
var minMaxTypes = map[string]bool{
	"int2": true, "int4": true, "int8": true, "float4": true, "float8": true, "numeric": true, "money": true, "oid": true,
	"text": true, "varchar": true, "bpchar": true, "name": true,
	"date": true, "time": true, "timetz": true, "timestamp": true, "timestamptz": true, "interval": true,
	"inet": true, "cidr": true,
}

// hasMinMax reports whether MIN and MAX accept values of c's type: one of
// minMaxTypes, an enum or an array.
func (s *stmt) hasMinMax(c *introspect.Column) bool {
	return c != nil && (c.IsArray || minMaxTypes[c.PGType] || s.c.Built.Catalog.Enum(baseSchema(c), c.PGType) != nil)
}

// distinctCols resolves the distinctOn argument to column names via the
// enum's Column bindings (collected into Built.OrderBy).
func (s *stmt) distinctCols(f *ast.Field) ([]string, error) {
	v, ok := s.argValue(f, "distinctOn")
	if !ok {
		return nil, nil
	}
	specs := s.c.Built.OrderBy[argTypeName(f, "distinctOn")]
	vals, _ := v.([]any)
	if len(vals) == 0 {
		if sv, isStr := v.(string); isStr {
			vals = []any{sv}
		}
	}
	var cols []string
	for _, item := range vals {
		name, _ := item.(string)
		spec, ok := specs[name]
		if !ok || spec.Column == "" {
			return nil, errUser("unknown distinctOn value %q", name)
		}
		cols = append(cols, spec.Column)
	}
	return cols, nil
}

// reorderForDistinct puts the DISTINCT ON columns at the head of the order
// terms (PostgreSQL requires them leftmost in ORDER BY), keeping a matching
// orderBy direction when one was given and dropping the duplicates.
func reorderForDistinct(terms []orderTerm, dcols []string) []orderTerm {
	if len(dcols) == 0 {
		return terms
	}
	used := map[string]bool{}
	var out []orderTerm
	for _, dc := range dcols {
		if used[dc] {
			continue
		}
		used[dc] = true
		desc := false
		for _, term := range terms {
			if term.plain() && term.col == dc {
				desc = term.desc
				break
			}
		}
		out = append(out, orderTerm{col: dc, desc: desc})
	}
	for _, term := range terms {
		if term.plain() && used[term.col] {
			continue
		}
		out = append(out, term)
	}
	return out
}

// encodeCursorSQL renders the offset cursor of the row numbered rnExpr;
// offsetExpr, when not empty, is the SQL of the bound page offset added to it.
func encodeCursorSQL(rnExpr, offsetExpr string) string {
	if offsetExpr == "" {
		return fmt.Sprintf("encode(convert_to('o:' || %s::text, 'UTF8'), 'base64')", rnExpr)
	}
	return fmt.Sprintf("encode(convert_to('o:' || (%s + %s)::text, 'UTF8'), 'base64')", rnExpr, offsetExpr)
}

func decodeCursor(cur string) (int, error) {
	raw, err := base64.StdEncoding.DecodeString(cur)
	if err != nil {
		return 0, errCursor("malformed cursor")
	}
	str := string(raw)
	if !strings.HasPrefix(str, "o:") {
		return 0, errCursor("malformed cursor")
	}
	n, err := strconv.Atoi(str[2:])
	if err != nil || n < 0 {
		return 0, errCursor("malformed cursor")
	}
	return n, nil
}

func toInt(v any) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case int:
		return int64(n), true
	case float64:
		return int64(n), true
	case string:
		i, err := strconv.ParseInt(n, 10, 64)
		return i, err == nil
	}
	return 0, false
}

// argTypeName returns the named type of an argument from the validated
// field definition (e.g. the filter input type or orderBy enum type).
func argTypeName(f *ast.Field, arg string) string {
	if f.Definition == nil {
		return ""
	}
	def := f.Definition.Arguments.ForName(arg)
	if def == nil {
		return ""
	}
	return def.Type.Name()
}

func joinLaterals(laterals []string) string {
	if len(laterals) == 0 {
		return ""
	}
	return "\n" + strings.Join(laterals, "\n")
}

func indent(sql string) string {
	return "  " + strings.ReplaceAll(sql, "\n", "\n  ")
}
