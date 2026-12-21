// Package advancedfilters is a built-in plugin extending the generated
// filter/orderBy surface with two features default generation leaves out:
//
//   - relation filters: filter a table by conditions on related rows — a
//     forward FK exposes the parent's filter directly
//     (posts: {author: {mood: {eq: HAPPY}}}), a reverse FK exposes a
//     {some|none|every} wrapper over the child's filter
//     (users: {postsByAuthorId: {some: {published: {eq: true}}}}). Both
//     compile to EXISTS subqueries inside the single statement. Each relation
//     also gets a Boolean existence variant, <rel>Exists
//     (posts: {authorExists: true}, users: {postsByAuthorIdExists: false}),
//     compiling to a bare (NOT) EXISTS over the join. A forward PERIOD FK
//     (PostgreSQL 18 temporal key) may reference several rows, so it gets
//     the reverse shape: a {some|none|every} wrapper and a <rel>Exists
//     variant. A reverse FK over a unique key gets the forward shape when
//     schema.single_relations is set.
//   - relational ordering: one-level orderBy over related rows, named
//     REL__COLUMN_{ASC,DESC} with a double underscore separating relation and
//     column (posts: orderBy: [AUTHOR__NAME_ASC]). Forward FKs sort by the
//     referenced parent row's column via a correlated scalar subquery;
//     reverse FKs, and forward PERIOD FKs, aggregate the related rows'
//     column (MIN for ASC, MAX for DESC). The related columns respect the
//     filters.indexed_only policy exactly like the table's own orderBy
//     values. Toggled via
//     plugins.settings.advanced_filters.relation_order (also off when
//     relations is off).
//   - computed-column filtering and ordering: stable/immutable row-type
//     functions whose extra arguments, if any, all have defaults become
//     filter fields and orderBy enum values (postCount: {gt: "5"}, orderBy:
//     [POST_COUNT_DESC]), compiled as function calls over the current row.
//     The defaults apply whatever arguments the selected field is given.
//
// The plugin only adds schema surface plus catalog bindings; the compiler
// reads the bindings from schema.Built and stays inert when they are absent,
// so disabling the plugin (plugins.disabled: [advanced_filters]) removes the
// feature completely. The two halves toggle independently via
// plugins.settings.advanced_filters.{relations,computed}.
//
// The surface is also tunable per object through smart comments (parsed
// directly from catalog comments, so this works even when the smart_comments
// plugin is disabled):
//
//   - "@omit filter" on a foreign key skips its relation filter (both
//     directions); "@omit many" on the foreign key or on the referencing
//     table skips the reverse relation filter and orderings; "@omit filter"
//     / "@omit order" on a computed function skips its filter field /
//     orderBy values.
//   - with plugins.settings.advanced_filters.relations_opt_in (or
//     computed_opt_in) set, the default flips: only foreign keys / computed
//     functions tagged "@filterable" get filter surface, and only those
//     tagged "@sortable" orderBy values.
//   - "@fieldName" / "@foreignFieldName" renames apply automatically (they
//     flow through the shared inflection pipeline).
//
// Note: computed columns are not covered by indexes (unless a matching
// expression index exists), so computed filter/order fields bypass the
// filters.indexed_only policy by nature.
package advancedfilters

import (
	"context"
	"slices"
	"strings"

	coreinflect "github.com/suprbdev/pdbcore/inflect"
	"github.com/suprbdev/pdbcore/introspect"
	"github.com/suprbdev/pdbcore/smarttags"
	"github.com/suprbdev/pdbq/internal/inflect"
	"github.com/suprbdev/pdbq/internal/omit"
	"github.com/suprbdev/pdbq/internal/schema"
)

type Plugin struct {
	relations     bool
	computed      bool
	relationOrder bool
	// *OptIn flip the per-object default: only @filterable-tagged foreign
	// keys / computed functions get filter surface, only @sortable-tagged
	// ones orderBy values.
	relationsOptIn bool
	computedOptIn  bool
}

// Name is the plugin's name in plugins.disabled and plugins.settings.
const Name = "advanced_filters"

// Settings is the plugins.settings.advanced_filters section.
type Settings struct {
	Relations      bool `koanf:"relations" doc:"Relation filters (forward, reverse some/none/every and the <rel>Exists variants)."`
	Computed       bool `koanf:"computed" doc:"Filtering and ordering by computed columns (stable functions of the row whose other arguments all have defaults; needs schema.functions). Computed filters are not index-backed, so they bypass filters.indexed_only."`
	RelationOrder  bool `koanf:"relation_order" doc:"One-level relational orderBy values (REL__COLUMN_ASC/_DESC); off as well when relations is off."`
	RelationsOptIn bool `koanf:"relations_opt_in" doc:"Only foreign keys tagged @filterable get relation filters, and only those tagged @sortable relational orderBy values."`
	ComputedOptIn  bool `koanf:"computed_opt_in" doc:"Only computed-column functions tagged @filterable get filter fields, and only those tagged @sortable orderBy values."`
}

// DefaultSettings returns the documented defaults: every half on, opt-in
// modes off.
func DefaultSettings() Settings {
	return Settings{Relations: true, Computed: true, RelationOrder: true}
}

// New builds the plugin from its settings.
func New(s Settings) *Plugin {
	return &Plugin{
		relations:      s.Relations,
		computed:       s.Computed,
		relationOrder:  s.RelationOrder,
		relationsOptIn: s.RelationsOptIn,
		computedOptIn:  s.ComputedOptIn,
	}
}

// filterOmits reports which halves of the filter surface a smart comment
// removes, honoring the opt-in mode, where the filter half needs
// @filterable and the order half @sortable, or their @behavior spellings
// +filterBy and +orderBy.
func filterOmits(comment string, optIn bool) (skipFilter, skipOrder bool) {
	tags, _ := smarttags.Parse(comment)
	skipFilter = optIn && !tags.Filterable() || omit.Hides(comment, omit.Filter)
	skipOrder = optIn && !tags.Sortable() || omit.Hides(comment, omit.Order)
	return skipFilter, skipOrder
}

func (p *Plugin) Name() string  { return Name }
func (p *Plugin) Priority() int { return 150 }

// ---- SchemaHook ----

func (p *Plugin) TransformSchema(_ context.Context, b *schema.Builder) error {
	if p.relations {
		p.addRelationFilters(b)
	}
	if p.relations && p.relationOrder {
		p.addRelationOrder(b)
	}
	// Computed filter/order fields only make sense when the computed fields
	// themselves are generated (schema.functions).
	if p.computed && b.Options.Functions {
		p.addComputed(b)
	}
	return nil
}

// addRelationFilters adds relation fields to every <Type>Filter input:
// forward FKs take the parent's filter, reverse FKs a quantified wrapper
// over the child's filter. Relation names reuse the object-field inflection
// so filter fields line up with selection fields.
func (p *Plugin) addRelationFilters(b *schema.Builder) {
	for _, t := range b.Catalog.Tables {
		in := filterInput(b, t)
		if in == nil {
			continue
		}
		// Forward: FK on t -> filter by the referenced parent row.
		for _, fk := range t.ForeignKeys {
			if skip, _ := filterOmits(fk.Comment, p.relationsOptIn); skip {
				continue
			}
			parent := b.Catalog.Table(fk.RefSchema, fk.RefTable)
			if parent == nil {
				continue
			}
			parentFilter := filterInput(b, parent)
			if parentFilter == nil {
				continue
			}
			relName := b.ForwardRelationName(t, fk)
			if !fk.ReferencesOne() {
				parentType := b.TypeForTable[parent.Schema+"."+parent.Name]
				addToManyFilter(in, relName, parent, fk, parentFilter.Name, ensureToMany(b, parentType, parentFilter.Name), true)
				continue
			}
			addToOneFilter(in, relName, parent, parentFilter.Name, "referenced", schema.FilterRelation{Forward: true, FK: fk})
		}
		// Reverse: FKs on other tables pointing at t -> quantified child filter.
		for _, child := range b.Catalog.Tables {
			for _, fk := range child.ForeignKeys {
				if fk.RefSchema != t.Schema || fk.RefTable != t.Name {
					continue
				}
				if skip, _ := filterOmits(fk.Comment, p.relationsOptIn); skip || omit.ManyHidden(child, fk) {
					continue
				}
				childFilter := filterInput(b, child)
				if childFilter == nil {
					continue
				}
				relName, single := b.BackwardRelation(child, fk)
				if single {
					addToOneFilter(in, relName, child, childFilter.Name, "referencing", schema.FilterRelation{FK: fk, Single: true})
					continue
				}
				childType := b.TypeForTable[child.Schema+"."+child.Name]
				addToManyFilter(in, relName, child, fk, childFilter.Name, ensureToMany(b, childType, childFilter.Name), false)
			}
		}
	}
}

// addToOneFilter adds the filter field of a to-one relation, taking the
// related table's filter directly, and its <rel>Exists variant. side says
// which way the relation goes in the descriptions; rel gives the binding's
// direction and foreign key.
func addToOneFilter(in *schema.Input, relName string, related *introspect.Table, filterType, side string, rel schema.FilterRelation) {
	rel.Table, rel.FilterType = related, filterType
	if in.Field(relName) == nil {
		match := rel
		in.AddField(&schema.InputField{
			Name:        relName,
			Type:        filterType,
			Description: "Rows whose " + side + " " + related.Name + " row matches.",
			Relation:    &match,
		})
	}
	if existsName := relName + "Exists"; in.Field(existsName) == nil {
		exists := rel
		exists.Exists = true
		in.AddField(&schema.InputField{
			Name:        existsName,
			Type:        "Boolean",
			Description: "True: the " + side + " " + related.Name + " row exists; false: it does not.",
			Relation:    &exists,
		})
	}
}

// addToManyFilter adds the quantified filter field and its <rel>Exists
// variant for a to-many relation: a reverse FK, or a forward PERIOD FK
// (forward set) whose child row may reference several rows.
func addToManyFilter(in *schema.Input, relName string, related *introspect.Table, fk *introspect.ForeignKey, filterType, wrapper string, forward bool) {
	side := "referencing"
	if forward {
		side = "referenced"
	}
	if in.Field(relName) == nil {
		in.AddField(&schema.InputField{
			Name:        relName,
			Type:        wrapper,
			Description: "Quantified filter over " + side + " " + related.Name + " rows.",
			Relation:    &schema.FilterRelation{Forward: forward, FK: fk, Table: related, FilterType: filterType},
		})
	}
	if existsName := relName + "Exists"; in.Field(existsName) == nil {
		in.AddField(&schema.InputField{
			Name:        existsName,
			Type:        "Boolean",
			Description: "True: at least one " + side + " " + related.Name + " row exists; false: none do.",
			Relation:    &schema.FilterRelation{Forward: forward, FK: fk, Table: related, FilterType: filterType, Exists: true},
		})
	}
}

// addRelationOrder adds one-level relational orderBy enum values,
// REL__COLUMN_{ASC,DESC} (double underscore separating the relation from the
// column): forward FKs sort by a column of the referenced parent row, reverse
// FKs by the MIN (ASC) / MAX (DESC) of a column over the referencing rows.
// The related table's columns pass through the same indexed-only policy as
// its own orderBy enum, and "@omit order" on the FK skips the values. A
// reverse FK to at most one row sorts by that row's column.
func (p *Plugin) addRelationOrder(b *schema.Builder) {
	for _, t := range b.Catalog.Tables {
		orderName := b.Inflect(inflect.KindOrderByTypeName, inflect.Input{Schema: t.Schema, Table: t.Name})
		en := b.Enums[orderName]
		if en == nil {
			continue
		}
		// Forward: FK on t -> sort by the referenced parent row's columns.
		for _, fk := range t.ForeignKeys {
			if _, skip := filterOmits(fk.Comment, p.relationsOptIn); skip {
				continue
			}
			parent := b.Catalog.Table(fk.RefSchema, fk.RefTable)
			if parent == nil {
				continue
			}
			addRelationOrderValues(b, en, b.ForwardRelationName(t, fk), parent, schema.OrderRelation{Forward: true, FK: fk})
		}
		// Reverse: FKs on other tables pointing at t -> aggregated child columns.
		for _, child := range b.Catalog.Tables {
			for _, fk := range child.ForeignKeys {
				if fk.RefSchema != t.Schema || fk.RefTable != t.Name {
					continue
				}
				if _, skip := filterOmits(fk.Comment, p.relationsOptIn); skip || omit.ManyHidden(child, fk) {
					continue
				}
				relName, single := b.BackwardRelation(child, fk)
				addRelationOrderValues(b, en, relName, child, schema.OrderRelation{FK: fk, Single: single})
			}
		}
	}
}

// addRelationOrderValues appends REL__COLUMN_{ASC,DESC} values for every
// orderable column of the related table: the columns behind its own plain
// orderBy values, so filters.indexed_only and column @omit order apply.
func addRelationOrderValues(b *schema.Builder, en *schema.Enum, relName string, related *introspect.Table, binding schema.OrderRelation) {
	prefix := coreinflect.EnumValue(relName) + "__"
	for _, c := range orderableColumns(b, related) {
		base := prefix + coreinflect.EnumValue(c.Name)
		if en.HasValue(base+"_ASC") || en.HasValue(base+"_DESC") {
			continue
		}
		rel := binding
		rel.Table, rel.Column = related, c.Name
		en.Values = append(en.Values,
			schema.EnumValue{Name: base + "_ASC", Relation: &rel},
			schema.EnumValue{Name: base + "_DESC", Relation: &rel, Desc: true},
		)
	}
}

// orderableColumns returns the columns behind t's plain (column-bound,
// ascending) orderBy values, in enum order.
func orderableColumns(b *schema.Builder, t *introspect.Table) []*introspect.Column {
	en := b.Enums[b.Inflect(inflect.KindOrderByTypeName, inflect.Input{Schema: t.Schema, Table: t.Name})]
	if en == nil {
		return nil
	}
	var out []*introspect.Column
	for _, v := range en.Values {
		if v.Column == "" || v.Desc || v.Computed != nil || v.Relation != nil || v.Distance || v.Rank || v.Similarity != "" || v.Vector != "" || v.Contrib != nil {
			continue
		}
		if c := t.Column(v.Column); c != nil {
			out = append(out, c)
		}
	}
	return out
}

// addComputed exposes eligible computed columns (see notComparable) as filter
// fields and orderBy enum values on their table. A function tagged to opt in
// (@filterable, @sortable or their @behavior spellings) that is not eligible
// is logged.
func (p *Plugin) addComputed(b *schema.Builder) {
	for _, f := range b.Catalog.Functions {
		skipFilter, skipOrder := filterOmits(f.Comment, p.computedOptIn)
		if skipFilter && skipOrder {
			continue
		}
		tags, _ := smarttags.Parse(f.Comment)
		warn := func(what, reason string) {
			b.Options.Logger.Warn("advanced_filters: computed column tagged for "+what+" is not exposed: "+reason,
				"function", f.Schema+"."+f.Name)
		}
		if reason := notComparable(b.Catalog, f); reason != "" {
			if tags.Filterable() || tags.Sortable() {
				warn("filtering or ordering", reason)
			}
			continue
		}
		t := b.Catalog.Table(f.Args[0].TypeSchema, f.Args[0].PGType)
		fieldName := b.Inflect(inflect.KindComputedField, inflect.Input{
			Schema: f.Schema, Table: t.Name, Function: f.Name,
		})
		in := filterInput(b, t)
		if in == nil && !skipFilter && tags.Filterable() {
			warn("filtering", "its table has no filter input")
		}
		if !skipFilter && in != nil && in.Field(fieldName) == nil {
			ret := &introspect.Column{Name: f.Name, PGType: f.ReturnType, TypeSchema: f.ReturnTypeSchema}
			if f.ReturnDomain != "" {
				ret = schema.FuncReturnColumn(b.Catalog, f)
			}
			in.AddField(&schema.InputField{
				Name:        fieldName,
				Type:        b.FilterInputFor(ret),
				Description: "Filter on the computed column " + fieldName + " (not index-backed).",
				Computed:    f,
			})
		}
		orderName := b.Inflect(inflect.KindOrderByTypeName, inflect.Input{Schema: t.Schema, Table: t.Name})
		en := b.Enums[orderName]
		if en == nil && !skipOrder && tags.Sortable() {
			warn("ordering", "its table has no orderBy enum")
		}
		if !skipOrder && en != nil {
			base := coreinflect.EnumValue(fieldName)
			if !en.HasValue(base+"_ASC") && !en.HasValue(base+"_DESC") {
				en.Values = append(en.Values,
					schema.EnumValue{Name: base + "_ASC", Computed: f},
					schema.EnumValue{Name: base + "_DESC", Computed: f, Desc: true},
				)
			}
		}
	}
}

// notComparable says why f cannot be filtered or ordered by as a computed
// column, or "" when it can: it takes a table row and nothing else without a
// default, is not volatile, and returns one value of a type with operators.
func notComparable(cat *introspect.Catalog, f *introspect.Function) string {
	switch {
	case len(f.Args) == 0 || cat.Table(f.Args[0].TypeSchema, f.Args[0].PGType) == nil:
		return "its first argument is not a row of an exposed table"
	case len(f.PolymorphicFamilies()) > 0:
		return "its signature is polymorphic"
	case !rowCallable(f):
		return "an argument after the row has no default"
	case f.Volatility == introspect.VolatilityVolatile:
		return "it is volatile"
	case f.ReturnsSet:
		return "it returns a set"
	case f.ReturnType == "void" || strings.HasPrefix(f.ReturnType, "_") ||
		cat.Table(f.ReturnTypeSchema, f.ReturnType) != nil || cat.Composite(f.ReturnTypeSchema, f.ReturnType) != nil:
		return "it does not return a scalar"
	case len(f.Args) > 1 && ambiguous(cat, f):
		return "an overload can be called with the row alone too"
	}
	return ""
}

// rowCallable reports whether f can be called with its first argument alone.
func rowCallable(f *introspect.Function) bool {
	return len(f.Args) > 0 && !slices.ContainsFunc(f.Args[1:], func(a introspect.FuncArg) bool { return !a.HasDefault })
}

// ambiguous reports whether PostgreSQL would reject a call of f with its row
// alone as not unique: another overload taking the row accepts it as well.
func ambiguous(cat *introspect.Catalog, f *introspect.Function) bool {
	return slices.ContainsFunc(cat.Functions, func(o *introspect.Function) bool {
		return o != f && o.Schema == f.Schema && o.Name == f.Name && rowCallable(o) &&
			o.Args[0].TypeSchema == f.Args[0].TypeSchema && o.Args[0].PGType == f.Args[0].PGType
	})
}

// filterInput resolves a table's <Type>Filter input, or nil when the table
// has no filterable columns (no filter input was generated).
func filterInput(b *schema.Builder, t *introspect.Table) *schema.Input {
	name := b.Inflect(inflect.KindFilterTypeName, inflect.Input{Schema: t.Schema, Table: t.Name})
	return b.Inputs[name]
}

// ensureToMany creates the shared <ChildType>ToManyFilter wrapper once.
func ensureToMany(b *schema.Builder, childType, childFilter string) string {
	name := childType + "ToManyFilter"
	if _, ok := b.Inputs[name]; ok {
		return name
	}
	b.Inputs[name] = &schema.Input{
		Name:        name,
		Description: "Quantified filter over related " + childType + " rows.",
		Fields: []*schema.InputField{
			{Name: "some", Type: childFilter, Description: "At least one related row matches."},
			{Name: "none", Type: childFilter, Description: "No related row matches."},
			{Name: "every", Type: childFilter, Description: "Every related row matches."},
		},
	}
	return name
}
