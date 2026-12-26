# Plugin author guide

> **Experimental.** The Go embedding and plugin API (the `pdbq` package, the hook interfaces and the pdbcore packages they expose) is outside the 1.0 compatibility promise and may change in a minor release. See [Compatibility and versioning](compatibility.md#experimental-features).

A **compile-time** plugin is any Go type implementing
one or more hook interfaces, registered in an ordered registry. Third
parties embed pdbq as a library:

```go
app := pdbq.New(cfg, pdbq.WithPlugins(myPlugin{}))
app.Serve(ctx)
```

[`examples/embed`](../examples/embed) is a complete program in a Go module of
its own: two plugins, a custom route and the GraphQL handler in one binary.
See [Embedding](#embedding-custom-routes-next-to-graphql).

Plugins can also be [loaded at startup](#loading-plugins-at-startup) by the released
binary. Those use a contract of their own, not the interfaces below.

## Loading plugins at startup

> **Experimental.** See [Compatibility and versioning](compatibility.md#experimental-features).

The released `pdbq` binary and image can load plugins when they start, without a
custom build. A loaded plugin can do three things:

| Part | What it does |
|---|---|
| `tags` | adds [smart comments](smart-comments.md) to tables, columns, constraints and functions, by pattern |
| `names` | changes generated names |
| `request` | sees every operation before it runs, and can refuse it or add transaction-local settings |

Anything else, such as wrapping SQL compilation, needs the Go API described in
the rest of this page.

A plugin is a directory with a `plugin.yaml`:

```yaml
api: 1
name: tenant_guard
version: 1.0.0
description: Requires a tenant claim and passes it to SQL.
products: [pdbq]
module: {file: plugin.wasm, sha256: "<hash of plugin.wasm>"}
tags:
  - {column: "public.*.password_hash", tags: ["@omit"]}
names:
  pdbq: [all_rows_field]
request:
  claims: [tenant]
  settings: [app.tenant]
```

`names` and `request` need code: a WebAssembly module, which runs in a sandbox
without access to files, the network or the environment. A plugin with only
`tags` has no module. In Go, the module is a small program:

```go
package main

import (
	"github.com/suprbdev/pdbcore/inflect"
	"github.com/suprbdev/pdbcore/plugin/wasm/guest"
)

func init() {
	guest.Register(guest.Plugin{
		Inflect: func(_ inflect.Kind, in inflect.Input, name string) string {
			return "list" + inflect.UpperCamel(in.Table)
		},
		BeforeRequest: func(q guest.Request) guest.Decision {
			tenant := q.Claims["tenant"]
			if tenant == "" {
				return guest.Decision{Reject: true, Reason: "no_tenant", Message: "a tenant claim is required"}
			}
			return guest.Decision{Settings: map[string]string{"app.tenant": tenant}}
		},
	})
}

func main() {}
```

```console
$ GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -o plugin.wasm .
$ sha256sum plugin.wasm            # goes into plugin.yaml
$ pdbq plugins inspect .            # what it asks for, and the configuration to paste
```

`pdbq plugins inspect` prints the entry that loads the plugin, with its hash:

```yaml
plugins:
  load:
    - path: /plugins/tenant_guard
      sha256: "<hash of plugin.yaml>"
      allow: [tags, names, request]
```

`allow` must list every part the plugin has. `plugin.yaml` holds the hash of the
module, so the one hash covers both files. See
[Configuration](configuration.md#the-knobs) for the other keys, and the
[design](https://github.com/suprbdev/pdbcore/blob/main/docs/plugins-design.md)
for the whole contract: settings, allowed tags, limits and security rules.

- **A problem with a plugin stops pdbq from starting:** a wrong hash, a missing
  grant, an unknown setting. `pdbq config validate` finds these without running
  the plugin.
- **Tags** apply before [contracts](contracts.md). A plugin cannot show what a
  comment in the database hides. A table it takes out of a contract with
  `@behavior -contract:<name>` is gone from that contract.
- **Names** are asked for once per name, for the kinds listed. A name that fails
  or comes back empty fails the build. In watch mode the previous schema stays.
- **Requests.** The hook runs after authentication, and after the request hooks of
  compiled-in plugins. It sees the operation's name and type, the contract, the role,
  the root fields (`allUsers`), each once, and the claims and headers that `plugin.yaml`
  lists. Fields nested below a root field are not listed, so do not use the hook to
  decide who may read a table: that is what [roles and row-level
  security](rls.md) are for.
- **A refusal** has the code `operation_rejected` and the plugin's reason:

```json
{"errors": [{"message": "a tenant claim is required",
  "extensions": {"code": "operation_rejected", "reason": "no_tenant"}}]}
```

- **A failure** of the hook, such as a crash or a timeout, refuses the operation
  with `internal`. The log has the details.
- A WebSocket operation has the headers of the handshake. A subscription is
  checked once, when it starts, not for every event.
- Settings from a plugin follow the rules of `pgexec.ValidateSetting`: it cannot set
  the role, the claims or a limit.
- `pdbq schema check` compares the database only. To notice what a new version of a
  plugin changes, compare the output of `pdbq schema print`.
- [Metrics](metrics.md) count and time every call.

## Hook surfaces

Implement only what you need; every hook is optional:

```go
type Plugin interface {            // required base
    Name() string                  // config key under plugins.settings
    Priority() int                 // lower runs earlier / outermost
}

type CatalogHook interface {       // mutate/filter the introspected catalog
    TransformCatalog(ctx context.Context, c *introspect.Catalog) error
}
type InflectionHook interface {    // control every generated name
    Inflect(kind inflect.Kind, in inflect.Input, next inflect.Next) string
}
type SchemaHook interface {        // add/remove/wrap fields & types
    TransformSchema(ctx context.Context, s *schema.Builder) error
}
type CompileHook interface {       // wrap SQL generation per root field
    WrapCompile(next compile.Func) compile.Func
}
type RequestHook interface {       // request lifecycle (auth, logging, tx policy)
    BeforeOperation(ctx context.Context, op *exec.Operation) (context.Context, error)
    AfterOperation(ctx context.Context, op *exec.Operation, res *exec.Result)
}
```

Import paths: `Plugin`, `CatalogHook` and `InflectionHook` — together with
`introspect.Catalog`, `inflect.Kind`/`Input`/`Next` and the naming helpers
(`inflect.UpperCamel`, `Singularize`, …) — are defined in the shared engine
module `github.com/suprbdev/pdbcore` (`pdbcore/plugin`, `pdbcore/introspect`,
`pdbcore/inflect`); a catalog- or naming-only plugin therefore compiles
against pdbcore alone and works in pdbr too. pdbq's `Kind*` constants
(`KindAllRowsField`, …) and `inflect.Default` stay in pdbq
(`internal/inflect`), as do the GraphQL-typed `SchemaHook`, `CompileHook` and
`RequestHook` (`internal/plugin`; re-exported for embedders through the
`pdbq` package: `pdbq.Plugin`, `pdbq.CatalogHook`, `pdbq.InflectionHook`,
`pdbq.SchemaHook`, `pdbq.CompileHook`, `pdbq.RequestHook`).

Inside a request, the executor attaches the in-flight operation to the
context before hooks and compilation run, so a `CompileHook` (whose
`compile.Func` only receives a context) can read the verified claims, role,
and operation metadata: `pdbq.OperationFromContext(ctx)` /
`pdbq.ClaimsFromContext(ctx)`.

A `BeforeOperation` hook adds transaction-local settings to the operation
through `op.Settings` (`op.Settings["app.tenant"] = "7"`), next to the ones
[`request_settings`](rls.md#request-settings) puts there. The names follow the
same rules as in the configuration: an operation with a setting that would
change the role, the claims or a limit fails.

A `compile.Statement` may carry a `Then` statement, run after it in the same
transaction with its result as `$1` (a custom mutation whose payload reads
tables; see [Mutations](mutations.md#what-the-payload-sees)). A
`CompileHook` that rewrites a statement returned by `next` keeps `Then`;
the field's value is what the last statement returns.

One plugin instance builds every schema the App serves: one per
[contract](contracts.md), and again on every watch-mode rebuild, while the
executors of earlier schemas keep serving. A plugin whose `CompileHook` or
`RequestHook` needs what its `SchemaHook` learned stores it in
`SchemaBuilder.Ext[<plugin name>]` and reads it back from the request's
schema (`compile.Request.Built.Ext`, `exec.Operation.Built.Ext`), never from
its own fields; `nested_mutations` does this.

Errors a hook returns reach the client with an `extensions.code`
([errors.md](errors.md#plugins)): a `BeforeOperation` error that is a
`*gqlerror.Error` carrying `Extensions["code"]` passes through unchanged,
any other one becomes `operation_rejected` with its message; a
`CompileHook` or a [connection field](#connection-fields) reports a client
error with `pdbq.UserErrorf` (code `invalid_argument`) or
`pdbq.UserErrorCodef(code, …)`, and any other compile error is `internal`.

Hooks compose middleware-style: call `next(...)` to continue the chain (the
innermost link is pdbq's default behaviour). Ordering is deterministic —
priority, then registration order.

## Connection fields

`SchemaBuilder.AddConnectionField` adds a field to every connection of a
table: the root one, those of relations and those of
[functions](functions.md#connections). Like `totalCount` and `aggregates`, it
is computed over the connection's filtered rows, not over its page.

```go
func (sizeTotal) TransformSchema(_ context.Context, b *pdbq.SchemaBuilder) error {
	err := b.AddConnectionField("public.item", pdbq.ConnectionField{
		Name:    "sizeTotal",
		Type:    "Int!",
		Args:    []pdbq.Arg{{Name: "atLeast", Type: "Int!", Default: "0"}},
		Columns: []string{"size"},
		Compile: func(c *pdbq.ConnectionFieldContext) (string, error) {
			size := c.Column("size")
			return `SELECT coalesce(sum(` + size + `), 0) FROM ` + c.From +
				` WHERE ` + c.Where + ` AND ` + size + ` >= ` + c.Bind(c.Args["atLeast"], "int"), nil
		},
	})
	if errors.Is(err, pdbq.ErrNotExposed) {
		return nil
	}
	return err
}
```

`Compile` returns a `SELECT` of one row and one column, which pdbq puts into
the operation's statement as a subquery. It runs for each time the field is
selected, and builds the SQL from:

| `ConnectionFieldContext` | |
|---|---|
| `From`, `Alias` | the FROM item of the rows and its alias |
| `Where` | the condition selecting them: `filter`, `condition` and, on a relation, the parent row; never empty |
| `Column(name)` | a column of the rows. Always refer to columns this way: in a mutation payload pdbq has to see which columns the field reads |
| `Args` | the arguments, variables resolved and defaults applied. `Int` is an `int64`, `Float` a `float64`, `ID` and enum values a `string`, lists `[]any`, input objects `map[string]any`; an argument without a value or default is missing |
| `Bind(value, type)` | a parameter of the statement, cast to the SQL type. Never write a value into the SQL |
| `NewAlias(prefix)` | an alias unused in the statement |
| `OrderBy(arg)` | the `ORDER BY` clause of an argument taking the table's own orderBy enum, `"[" + b.OrderByType(table) + "!]"`, ending with the primary key |
| `Object(values)` | the selection as a JSON object, for a field returning an object type added to `SchemaBuilder.Objects`; `values` holds the SQL of each of its (scalar) fields |

- **Security.** The subquery runs as the request's role, so row-level
  security applies to the rows it reads. pdbq cannot tell what the SQL
  reveals: list the columns whose values it does in `Columns`.
  `AddConnectionField` then fails with `pdbq.ErrNotExposed` in a schema that
  hides one of them (`@omit read`, a [contract](contracts.md)) or has no
  connection of the table.
- **Cost.** `Cost` (10 by default, like
  [`aggregates.scan_cost`](aggregates.md)) is added to the operation's cost
  estimate each time the field is selected. The page size does not bound
  what the field reads; limit the size of its result yourself.
- **Types.** `Type` may use the schema's types, a scalar declared with
  `SchemaBuilder.AddScalar(name, description)`, or an object type. The value
  is what `json_build_object` makes of the column.
- A field cannot be combined with `distinctOn` in one connection
  (`invalid_argument`), as `aggregates` cannot.
- Rows of a function's connection come from one call of the function, shared
  with the page, and may repeat.

`examples/embed` has a histogram and a CSV export with an order and a limit
of its own.

## Embedding: custom routes next to GraphQL

`App.Handler` returns the GraphQL server as an `http.Handler`. A route of your
own can share its authentication, schema and row-level security:

```go
app := pdbq.New(cfg, pdbq.WithPlugins(histogram{}, export{}))
defer app.Close()
graphql, err := app.Handler(ctx)
if err != nil {
	return err
}
mux := http.NewServeMux()
mux.Handle("/", graphql)
mux.HandleFunc("GET /items.csv", func(w http.ResponseWriter, r *http.Request) {
	id, err := app.Authenticate(r)
	if err != nil {
		pdbq.WriteAuthError(w, err)
		return
	}
	res, err := app.ExecuteAs(r.Context(), id, pdbq.ExecRequest{
		Query:            `{ allItems { csv } }`,
		StatementTimeout: 5 * time.Second,
	})
	…
})
```

- **`Authenticate(r)`** applies the rules of `/graphql` and returns the
  request's `Identity`: the claims, the role and the settings of
  [`request_settings.headers`](rls.md#request-settings). A refusal is a
  `*pdbq.AuthError` with the HTTP status, the error code and the
  `WWW-Authenticate` challenge; `WriteAuthError` answers with it as
  `/graphql` does.
- **`ExecuteAs(ctx, id, req)`** runs a GraphQL request on the schema being
  served. It follows watch-mode rebuilds and has the document cache, hooks,
  limits and metrics of `/graphql`. GraphQL errors are in the result; the
  returned error means that the request did not start. `App.Execute`, by
  contrast, loads the catalog and builds the schema on every call.
  - `req.StatementTimeout` lowers `statement_timeout` for the request; it
    never raises the configured one.
  - `req.Settings` adds transaction-local settings.
  - With [contracts](contracts.md), `req.Contract` must name one.
  - `server.request_timeout` and the persisted-query allowlist do not apply:
    bound the request with `ctx`, and never pass a client's query text on
    where `/graphql` would refuse it. The CSRF check does not apply either;
    a route that writes needs its own if cookies authenticate it.
- **`RunAs(ctx, id, fn)`** calls `fn` in a transaction with the identity's
  role, claims and settings, for SQL of your own such as an `ETag` query.
  `fn` may run again after a serialization failure. `App.Pool` runs as the
  connection role instead, which usually bypasses row-level security.

`ExecuteAs` and `RunAs` return `pdbq.ErrNotServing` before `Handler` or
`Serve` has built the schema and after `Close`. An `Identity` can also be
written by hand (`pdbq.Identity{Role: "worker"}`); `roles.allowed` is not
checked then, and with `roles.switch` on, one without a role is refused with
`pdbq.ErrNoRole`.

## Built-in plugins and their settings

Plugin names are snake_case: `smart_comments` (priority 50),
`simple_names` (100), `advanced_filters` (150), `postgis` (160), `contrib`
(170), `aggregates` (180) and `nested_mutations` (200). Users disable a
built-in by name in `plugins.disabled`; any other name is a config error with
a "did you mean" hint (`smart-comments` → `smart_comments`). A plugin added
with `pdbq.WithPlugins` is enabled by registering it.

Each configurable built-in has a typed settings section under
`plugins.settings.<name>`, declared by its package as a `Settings` struct
(with `koanf` and `doc` tags, a `DefaultSettings()` and, where values are
constrained, a `Validate()` run by config validation) and passed to its
`New`. Unknown keys are config errors, and environment variables decode like
any other key:

```console
$ PDBQ_PLUGINS_SETTINGS_ADVANCED__FILTERS_RELATIONS=false pdbq serve
$ PDBQ_PLUGINS_SETTINGS_NESTED__MUTATIONS_MAX__DEPTH=2 pdbq serve
```

(`__` keeps the underscore inside `advanced_filters` and `max_depth`.) The
`aggregates` plugin is the exception: it is configured by the top-level
`aggregates` section (`PDBQ_AGGREGATES_ENABLED=true`), whose `enabled`
gate has the same name in pdbr; see [Aggregates](aggregates.md#settings).

| Key | Default | Effect |
|---|---|---|
| `simple_names.enabled` | `false` | short names (`users`, `user(id:)`, `updateUser`, `author`, `posts`) instead of PostGraphile v4's |
| `advanced_filters.relations` | `true` | relation filters (forward, reverse `some`/`none`/`every`, `<rel>Exists`) |
| `advanced_filters.computed` | `true` | filtering and ordering by computed columns |
| `advanced_filters.relation_order` | `true` | relational orderBy values (`REL__COLUMN_ASC`) |
| `advanced_filters.relations_opt_in` | `false` | only `@filterable` foreign keys get relation filters, only `@sortable` ones relational orderBy values |
| `advanced_filters.computed_opt_in` | `false` | only `@filterable` computed columns get filter fields, only `@sortable` ones orderBy values |
| `postgis.filters` | `true` | `GeoJSONFilter`, `RasterFilter` |
| `postgis.derived` | `true` | derived and raster accessors |
| `postgis.ordering` | `true` | distance ordering, `<field>Distance`, their `near:` references |
| `postgis.projection` | `true` | `buffer:`, `simplify:`, `transform:`, `precision:` |
| `postgis.typed_geometry` | `false` | typed geometry objects instead of `GeoJSON` |
| `contrib.filters` | `true` | contrib filter operators and rank fields ([Contrib](contrib.md#settings)) |
| `contrib.ordering` | `true` | rank, similarity and distance ordering |
| `nested_mutations.max_depth` | `3` | nesting levels per root field (`>= 1`) |
| `nested_mutations.max_operations` | `50` | nested operations per root field (`>= 1`) |

`smart_comments` has no settings.

## Worked example 1: simple_names

`internal/plugins/simplenames` is a pure naming plugin with zero core
changes. It is registered but inert until `plugins.settings.simple_names.enabled`
is set, the way `@graphile-contrib/pg-simplify-inflector` is an opt-in on top
of PostGraphile's verbose default. It overrides a handful of `inflect.Kind`s
and delegates everything else to `next`:

| Default (PostGraphile v4) | simple_names |
|---|---|
| `allUsers` | `users` |
| `userById(id:)` | `user(id:)` |
| `updateUserById`, `deleteUserById`, `upsertUserById` | `updateUser`, `deleteUser`, `upsertUser` (primary key only) |
| `userByAuthorId` (FK `author_id` or `authorId`) | `author` |
| `userByAuthor`, `userByOrgIdAndUserId` (any other FK) | same |
| `postsByAuthorId` (`posts` has one FK to `users`) | `posts` |
| `transfersByFromId` (`transfers` has several FKs to `users`) | same |
| `profileByUserId` (`schema.single_relations`, `profiles` has one FK to `users`) | `profile` |

The names come from the schema's shape alone. It also implements
`CatalogHook`, not to change the catalog but to capture it, so it can count
a child table's foreign keys to the parent. A relation whose name is already
a field of its type (a column, another relation, a computed column) is a
schema build error naming the type, the field and the constraint; rename it
with `@fieldName` / `@foreignFieldName` on the constraint
([smart-comments.md](smart-comments.md)). Other residual field-name
collisions are caught by the schema builder, which keeps the first field and
logs a warning.

## Worked example 2: advanced_filters

`internal/plugins/advancedfilters` shows the "schema surface + metadata"
pattern: the plugin implements only `SchemaHook`, yet changes compiled SQL.

- It adds relation fields to every `<Type>Filter` input — a forward FK takes
  the parent's filter directly (`PostFilter.userByAuthorId: UserFilter`), a reverse
  FK takes a `{some|none|every}` wrapper (`UserFilter.postsByAuthorId:
  PostToManyFilter`), and each direction gets a Boolean existence variant
  (`PostFilter.userByAuthorIdExists: Boolean`, `UserFilter.postsByAuthorIdExists:
  Boolean`) compiling to a bare `(NOT) EXISTS` — adds one-level relational
  orderBy values (`USER_BY_AUTHOR_ID__EMAIL_ASC` on posts,
  `POSTS_BY_AUTHOR_ID__TITLE_DESC` on users; reverse relations aggregate with
  `MIN`/`MAX`) — and exposes eligible
  computed columns (stable functions whose arguments after the row all have
  defaults, which apply) as filter fields and orderBy enum values
  (`postCount: BigIntFilter`, `POST_COUNT_DESC`).
- Each added field carries a binding (`InputField.Relation`,
  `InputField.Computed`, `EnumValue.Computed`, `EnumValue.Relation`) that
  `Builder.Build()` copies
  into `schema.Built`. The core compiler consults those tables when it meets
  a filter key with no column mapping — relations become `EXISTS` subqueries,
  computed columns become function calls over the current row — and stays
  inert when they are empty, so disabling the plugin removes the feature
  end to end. No `CompileHook` needed.
- Forward relation names come from `Builder.ForwardRelationName`, which
  inflects `KindRelationForward`, or `KindRelationForwardMany` for a
  temporal (`PERIOD`) foreign key; such a key may reference several rows
  (`ForeignKey.ReferencesOne()` is false), so it gets the reverse-relation
  shapes (see [Temporal keys](temporal.md)).
- Backward relation names come from `Builder.BackwardRelation`, which also
  reports whether the relation is a single object (`schema.single_relations`
  over a unique foreign key). It inflects `KindRelationBackward`, or
  `KindRelationBackwardOne` for a single object, which gets the
  forward-relation shapes.

The halves toggle independently:
`plugins.settings.advanced_filters.relations` and `...computed` (both default
true), plus `...relation_order` (default true, also off when `relations` is
off) for the relational orderBy values. Computed filters are not
index-backed, so they sidestep the `filters.indexed_only` policy by nature —
leave `computed: false` if that matters for your workload. Relational order
columns *do* respect `filters.indexed_only`, exactly like the related table's
own orderBy enum.

The built-in `postgis` plugin (priority 160) follows exactly this shape for
PostGIS columns: it adds `GeoJSONFilter` fields, derived accessors,
projection arguments and distance-ordering enum values plus their bindings
(and the raster accessors, pixel value, statistics and `RasterFilter`),
and the core compiler reads the bindings without a `CompileHook`. See
[PostGIS](postgis.md). The `contrib` plugin (priority 170) does the same for
full-text, pg_trgm, unaccent, hstore, ltree, range, inet, pgvector, cube
and earthdistance columns (vocabulary operators, `<field>Rank` and
`<field>Headline` fields, rank, similarity, vector, cube and earth distance
ordering); see
[Contrib types](contrib.md). Fields whose values are expensive to compute
declare it on their binding: `FieldMeta.RowCost` is charged each time the
field is evaluated (headlines, raster pixel values and summary statistics) and `FieldMeta.ArgCost` per argument given a
non-null value (the spatial `buffer:`), both in the cost estimate. The `aggregates` plugin (priority 180, opt-in)
adds `@graphile/pg-aggregates`-style connection, grouped, relational-order and
relational-filter aggregates the same way: `FieldMeta.Aggregate`,
`InputField.Aggregate`, `EnumValue.GroupBy` and `OrderRelation.Aggregate`
bindings carry SQL templates the core compiler renders inside the statement,
and `FieldMeta.ScanCost` feeds the cost estimate; see
[Aggregates](aggregates.md).

## Worked example 3: smart_comments

`internal/plugins/smartcomments` combines three hooks to turn PostgreSQL
`COMMENT` tags (`@omit`, `@name`, `@primaryKey`, …) into schema customization
(full tag reference: `docs/smart-comments.md`):

- **CatalogHook** — parses and indexes every comment's tags, then edits the
  catalog: fully-omitted tables/functions/constraints are removed, mutation
  omits clear privilege flags, `@primaryKey`/`@unique`/`@foreignKey` add
  logical constraints (`@foreignKey` on composite types too), `@notNull` fixes view nullability, `@filterable` adds
  a synthetic index (the builder's indexed-only allow set). It then drops
  what an omitted object would leave reachable: keys over a column hidden
  from read, and functions over an omitted table's rows.
- **InflectionHook** — `@name` replaces the pg identifier at the *head* of
  the naming chain and delegates to `next`, so downstream naming plugins
  (`simple_names`) and the default inflector derive everything from the new
  name; `@fieldName`/`@foreignFieldName` short-circuit with exact names.
  This is why the plugin runs at priority 50 (before `simple_names` at 100).
- **SchemaHook** — removes what has no catalog representation (per-action
  table/column omits, orderBy and distinctOn values), marks fields `@deprecated`, and strips
  tag lines from GraphQL descriptions. It runs before `advanced_filters`
  (150), so a dropped `<Type>Filter` is never referenced by relation filters.

`advanced_filters` reads the same tags straight from the catalog (`@omit
filter` on a FK, opt-in via `relations_opt_in`/`computed_opt_in` settings), so
per-object filter tuning works even with `smart_comments` disabled. Every
plugin decides through `internal/omit`, the one place that maps tags to the
surfaces they hide.

## Worked example 4: nested_mutations

`internal/plugins/nestedmutations` exercises the schema and compile hook
surfaces. Its input shapes follow
[postgraphile-plugin-nested-mutations](https://github.com/mlipscombe/postgraphile-plugin-nested-mutations).

### Input shape

Every row input (`PostInput`, the create values) and patch (`PostPatch`) gets one
field per foreign key, in both directions, named like the relation field of
the row type (`userByAuthorId`, `postsByAuthorId`; `@fieldName`/`@foreignFieldName`
rename both). Its type lists the operations on the related rows:

| Operation | Forward (`post.userByAuthorId`, the FK is on this row) | Backward (`user.postsByAuthorId`, the FK points here) |
|---|---|---|
| `connectBy<Key>`, `connectByNodeId` | look the row up and point this row's FK at it | point the row's FK at this row |
| `create` | insert the row and point this row's FK at it | insert rows referencing this row |
| `updateBy<Key>`, `updateByNodeId` (patches only) | patch the row this row references | patch rows that reference this row |
| `deleteBy<Key>`, `deleteByNodeId` (patches only) | delete the row this row references | delete rows that reference this row |
| `disconnectBy<Key>`, `disconnectByNodeId` (patches only) | clear this row's FK if it references the row | clear the FK of rows that reference this row |

`<Key>` is each primary key and unique constraint of the related table
(`connectById`, `connectByEmail`, `connectByRoomIdAndValidAt`); the
`ByNodeId` variants exist when its type implements `Node`. A forward
operation takes one input, a backward one a list (a single object is
coerced to a one-element list):

```graphql
mutation {
  updateUserById(input: {id: 1, userPatch: {
    fullName: "Ada"
    postsByAuthorId: {
      connectById: [{id: 7}]
      create: [{title: "New"}]
      updateById: [{id: 3, postPatch: {title: "Renamed"}}]
      deleteByNodeId: [{nodeId: "WyJQb3N0IiwgNF0="}]
    }
  }}) { user { postsByAuthorId { totalCount nodes { title } } } }
  createPost(input: {post: {title: "Hi", userByAuthorId: {connectByEmail: {email: "ada@example.com"}}}}) {
    post { userByAuthorId { fullName } }
  }
}
```

- Create inputs take `<Type><Relation>NestedInput` (`PostUserByAuthorIdNestedInput`,
  `UserPostsByAuthorIdNestedInput`), which only offers `connect…` and
  `create`: a row being created references nothing yet and nothing
  references it. Patches take `<Type><Relation>NestedPatchInput` with every
  operation.
- Key inputs are `<Type><Verb>By<Key>Input` (`UserConnectByEmailInput {
  email }`, `UserDeleteByIdInput { id }`) and `<Type><Verb>ByNodeIdInput {
  nodeId }`; update inputs add the patch as `<type>Patch`
  (`UserUpdateByIdInput { id, userPatch: UserPatch! }`), the same
  `<type>Patch` field the root update mutations take, which may
  carry nested fields itself.
- An operation is only offered when the role may run it and the input may
  write the columns it sets: `create` needs the related create input,
  `update` its patch, `delete` the `DELETE` privilege; operations that set
  an FK (`connect…`, `create`, `disconnect…`) need its columns in the input
  that would otherwise set them (an FK column hidden by `@omit create` or
  `@omit update` gets no such operation on that input) and the referenced
  columns readable (an FK referencing a column tagged `@omit read` gets none,
  since they would copy the hidden value into the readable FK column), and
  `disconnect…` needs all of them nullable (a `NOT NULL` FK has no
  disconnect fields). `@omit many` on the FK or the referencing table
  removes the one-to-many nested field.
- A forward field takes at most one of `create`, `connect…` and
  `disconnect…` (they set this row's FK), plus any `update…` and
  `delete…`, which only reach the row this row references before the
  mutation. Forward delete leaves the FK alone, so the database's `ON
  DELETE` action applies; pair it with `disconnect…` to clear a nullable FK
  in the same mutation. Backward fields take any combination; `update…`,
  `delete…` and `disconnect…` only reach rows that reference this row.
- A patch may not change a column that a backward nested field of the same
  row matches its children on (the referenced key); that is a client error.
- `connect…`, `update…` and `delete…` must match a row, and so must the key
  of an update mutation using nested fields: a key that matches nothing
  (missing, or filtered out by RLS) fails the whole mutation with
  `nested_mutations: <path> matched 0 rows` (code `not_found`, e.g.
  `postsByAuthorId.updateById[0]` or `updateUserById`). `disconnect…` of a
  row that is not linked does nothing.
- At most `plugins.settings.nested_mutations.max_operations` operations
  (default 50, each list item counting once) run per root field, nested at
  most `max_depth` levels (default 3).
- The bulk mutations (`createManyUsers`, `updateManyUsers`) and upserts take no
  nested fields; using one is an error.
- A row may be modified only once per statement (a PostgreSQL rule for
  data-modifying CTEs): two operations updating the same row leave only one
  change, and an operation then reports `matched 0 rows`.
- **Referential actions are not reflected in the payload.** `ON DELETE
  CASCADE`/`SET NULL`/`SET DEFAULT` and `ON UPDATE CASCADE` run as
  triggers after the statement's last query, so rows they change or delete
  still show in the payload as they were before them (a forward
  `deleteBy…` whose FK cascades to this row returns the row although it is
  gone). The database state is correct; query it again to see the result.

Differences from the PostGraphile plugin: the relation fields keep pdbq's
relation names instead of `<table>To<Columns>`/`<tables>Using<Columns>`,
forward `update…`/`delete…` act on the referenced row instead of relinking,
create inputs offer no update/delete/disconnect, and there is no
`deleteOthers`. The root mutations take PostGraphile v4's shapes
(`createPost(input: {post: {…}})`, `updatePostById(input: {id, postPatch})`),
as without the plugin.

### Hooks

- **SchemaHook** — walks foreign keys and adds the nested fields above to
  create inputs and patches, relaxing FK columns a nested operation can
  supply to optional in create inputs (the database still enforces `NOT
  NULL`).
- **CompileHook** — when a create or update mutation actually uses a nested
  field, it replaces the DML with one multi-CTE statement: forward
  operations (lookups, inserts, `UPDATE … RETURNING`, `DELETE … RETURNING`)
  first, then the main row's `INSERT` or `UPDATE … FROM <parent CTEs>`,
  then the backward operations joined to the main row's CTE. A patch that
  sets no column locks the row with `SELECT … FOR UPDATE` instead, which
  still requires the `UPDATE` privilege and passes the table's `UPDATE`
  policies. Each operation that must match a row adds a guard, `(SELECT
  CASE WHEN count(*) > 0 THEN true ELSE concat('nested_mutations: …',
  count(*), ' rows')::boolean END FROM <cte>)`. `compile.MutationStatement`
  evaluates the guards in a `MATERIALIZED` CTE scanned as the outer side of
  a `LEFT JOIN LATERAL` with the payload, so they run even when the payload
  is empty, and a failing guard raises inside the statement: it is atomic
  even without a transaction. Values go through
  `compile.ParamSet.Value`/`KeyValue` (enum labels, contrib and PostGIS
  constructors) and key comparisons through `compile.EqualOperator`
  (citext).

  The payload is compiled with `compile.MutationPayload`. Rows written by
  CTEs are invisible to same-statement table scans, so it passes row-source
  overrides mapping every table the chain wrote to a visibility CTE:
  `__vis_n AS NOT MATERIALIZED (SELECT <cols> FROM <table> WHERE <not
  replaced or deleted> UNION ALL SELECT <cols> FROM <insert and update
  CTEs> …)`. Replaced and deleted rows are excluded by a `NOT NULL` key the
  operation leaves alone, matched against its returned rows (or by the
  operation's key lookup when it patches every such key). Every payload
  relation, connection, `totalCount`, relation filter and relational
  `orderBy` over that table reads the CTE, so the payload sees the table as
  it stands after the statement. The table half stays subject to the
  role's RLS policies, and the returned rows already passed them (an
  `INSERT`/`UPDATE … RETURNING` whose new row fails a `SELECT` policy is an
  error, rolling back the whole statement). Every operation runs as the
  request's role, so `UPDATE`/`DELETE` policies narrow what it can match.

  `RETURNING` and `SELECT` need the `SELECT` privilege per column, so
  nothing selects `*`: once the payload is compiled, its
  `MutationPayload.Aliases` and `compile.ReferencedColumns` give the
  columns it reads through each override and `__mut`. Visibility CTEs
  project only those (and are left out for tables the payload does not
  read), and each CTE's `RETURNING` list is resolved to the columns the
  payload, the visibility CTEs and the other CTEs (FK copies, child
  matching, exclusion keys) read from it.
