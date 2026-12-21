package schema

import (
	"errors"
	"fmt"
	"slices"

	"github.com/suprbdev/pdbcore/introspect"
	"github.com/suprbdev/pdbq/internal/inflect"
	"github.com/suprbdev/pdbq/internal/omit"
)

// ErrNotExposed is returned by [Builder.AddConnectionField] when the schema
// being built has no connection of the table, or hides a column the field
// reads: they do not exist, or a smart comment, a contract or a missing
// privilege leaves them out.
var ErrNotExposed = errors.New("not exposed by this schema")

// DefaultConnectionFieldCost is the cost-estimate surcharge of a
// [ConnectionField] that sets no Cost, the default of aggregates.scan_cost.
const DefaultConnectionFieldCost = 10

// ConnectionField is a field a plugin adds to the connections of a table
// (<Type>Connection), computed over the connection's filtered rows rather
// than its page, like totalCount.
type ConnectionField struct {
	Name string
	// Type is the SDL type of the field ("[Int!]!"): a scalar, an enum, an
	// object type of [ConnectionSQL.Object], or lists of them. Declare new
	// scalars with [Builder.AddScalar].
	Type        string
	Description string
	Args        []Arg
	// Columns names the columns whose values the field reveals. The schema
	// does not get the field when one of them is hidden from reads.
	Columns []string
	// Cost is the surcharge the field adds to the cost estimate of an
	// operation, 0 meaning DefaultConnectionFieldCost.
	Cost int
	// Compile renders the field; see ConnectionFieldFunc.
	Compile ConnectionFieldFunc
}

// ConnectionFieldFunc returns the SELECT statement computing a
// [ConnectionField]: one row with one column, whose value becomes the
// field's JSON value as json_build_object converts it. It runs for every
// field selected, on concurrent requests. An error made with UserErrorf
// reaches the client, any other one is an internal error.
type ConnectionFieldFunc func(c *ConnectionFieldContext) (string, error)

// ConnectionFieldContext is what a [ConnectionFieldFunc] renders from.
type ConnectionFieldContext struct {
	// Table is the table (or view) whose rows the connection holds.
	Table *introspect.Table
	// Alias is the alias the rows are read under in From and Where. Refer
	// to their columns with [ConnectionSQL.Column].
	Alias string
	// From is the FROM item of the rows, Alias included. The rows of a
	// function may hold the same row more than once.
	From string
	// Where is the condition selecting the connection's rows: its filter
	// and condition arguments and, on a relation, the parent row. It is
	// never empty, and other conditions can be added with AND.
	Where string
	// Args holds the field's arguments with variables resolved and defaults
	// applied; one that was not given and has no default is missing. An Int
	// is an int64, a Float a float64, an ID or enum value a string, a list a
	// []any and an input object a map[string]any. Values of custom scalars
	// arrive as the client sent them.
	Args map[string]any
	ConnectionSQL
}

// ConnectionSQL renders the parts of a [ConnectionField] that belong to the
// statement being compiled.
type ConnectionSQL interface {
	// Column returns the reference to a column of the connection's rows.
	// Naming a column the table does not have fails the field.
	Column(name string) string
	// Bind adds v to the statement's parameters and returns its
	// placeholder, cast to the SQL type pgType ("int", "text[]"). Values
	// must never be written into the SQL text.
	Bind(v any, pgType string) string
	// NewAlias returns an alias unused in the statement, starting with
	// prefix.
	NewAlias(prefix string) string
	// OrderBy renders the argument arg, a list of the table's orderBy enum
	// (see [Builder.OrderByType]), as an ORDER BY clause over the
	// connection's rows that ends with the primary key. It is empty for a
	// table without a primary key when nothing is ordered by. Distance and
	// rank values use the connection's near and filter arguments.
	OrderBy(arg string) (string, error)
	// Object renders the field's selection as a JSON object, for a field
	// whose type is an object type: values holds the SQL expression of
	// every field of that type, by name. Nested objects are not supported.
	Object(values map[string]string) (string, error)
}

// AddConnectionField adds f to the connections of table ("schema.table"):
// the root one, those of relations and those of functions returning the
// table's rows. It fails with [ErrNotExposed] when the schema has no such
// connection or hides one of f.Columns, and with another error when f is
// incomplete or the connection already has a field of that name.
func (b *Builder) AddConnectionField(table string, f ConnectionField) error {
	t, conn := b.connection(table)
	if conn == nil {
		return fmt.Errorf("connection field %s: connection of %s: %w", f.Name, table, ErrNotExposed)
	}
	for _, name := range f.Columns {
		if c := t.Column(name); c == nil || omit.Column(c, omit.Read) {
			return fmt.Errorf("connection field %s: column %s of %s: %w", f.Name, name, table, ErrNotExposed)
		}
	}
	switch {
	case f.Name == "" || f.Type == "" || f.Compile == nil:
		return fmt.Errorf("connection field %q of %s: Name, Type and Compile are required", f.Name, table)
	case f.Cost < 0:
		return fmt.Errorf("connection field %s of %s: Cost must not be negative", f.Name, table)
	case conn.Field(f.Name) != nil:
		return fmt.Errorf("connection field %s of %s: %s already has a field of that name", f.Name, table, conn.Name)
	}
	cost := f.Cost
	if cost == 0 {
		cost = DefaultConnectionFieldCost
	}
	conn.AddField(&Field{
		Name:        f.Name,
		Type:        f.Type,
		Description: f.Description,
		Args:        slices.Clone(f.Args),
		Meta:        &FieldMeta{Kind: KindConnectionField, Table: t, ScanCost: cost, Compile: f.Compile},
	})
	return nil
}

// connection returns the table named "schema.table" and its connection
// type, nil when the schema has none.
func (b *Builder) connection(table string) (*introspect.Table, *Object) {
	typeName, ok := b.TypeForTable[table]
	if !ok {
		return nil, nil
	}
	for _, t := range b.Catalog.Tables {
		if tableKey(t.Schema, t.Name) == table {
			return t, b.Objects[typeName+"Connection"]
		}
	}
	return nil, nil
}

// OrderByType returns the name of the orderBy enum of table
// ("schema.table"), or "" when it has none. An argument of type
// "[<name>!]" can be rendered with [ConnectionSQL.OrderBy].
func (b *Builder) OrderByType(table string) string {
	t, _ := b.connection(table)
	if t == nil {
		return ""
	}
	name := b.Inflect(inflect.KindOrderByTypeName, inflect.Input{Schema: t.Schema, Table: t.Name})
	if b.Enums[name] == nil {
		return ""
	}
	return name
}

// AddScalar declares the custom scalar name with an optional description,
// unless the schema has it already.
func (b *Builder) AddScalar(name, description string) {
	if slices.Contains(b.Scalars, name) || slices.Contains(builtinScalars, name) {
		return
	}
	b.Scalars = append(b.Scalars, name)
	if description != "" {
		if b.ScalarDescriptions == nil {
			b.ScalarDescriptions = map[string]string{}
		}
		b.ScalarDescriptions[name] = description
	}
}
