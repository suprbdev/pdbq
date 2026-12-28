# Migrating from PostGraphile

pdbq is a PostGraphile-style server: it introspects PostgreSQL, generates a
Relay-style GraphQL schema and keeps PostGraphile's smart-comment vocabulary
and payload shapes where it can. It is not a port, so names and a few
behaviors differ. This guide is for people moving an existing PostGraphile v4
or v5 deployment. It lists what maps directly, what differs and what is
missing, then gives a migration order.

> **Re-check against the version you deploy.** This guide describes pdbq
> 1.0. Configuration keys, the CLI, the HTTP and GraphQL surface and error
> codes are covered by the [1.0 compatibility promise](compatibility.md);
> check [upgrading.md](upgrading.md) for what changed from 0.x and re-run
> `pdbq schema print` against the version you deploy.

Two facts shape everything else: pdbq compiles each GraphQL root field to
**one SQL statement** (there are no resolvers to wrap or extend), and it is a
single Go binary configured by YAML, environment variables and flags rather
than a Node application with plugins.

## Start by diffing the schema

The fastest way to see what a client must change is to dump both schemas and
compare them:

```console
$ pdbq --config pdbq.yaml schema print > pdbq.graphql
$ # PostGraphile v4: postgraphile --export-schema-graphql postgraphile.graphql ...
$ diff -u postgraphile.graphql pdbq.graphql
```

`pdbq schema print` needs no running server. pdbq's default naming is
PostGraphile v4's, so the diff shows real differences rather than naming
noise.

## Naming

| PostGraphile v4 | pdbq (default) | pdbq with `plugins.settings.simple_names.enabled: true` |
|---|---|---|
| `allUsers` | `allUsers` | `users` |
| `userById(id:)` | `userById(id:)` | `user(id:)` |
| `userByEmail(email:)` (unique key) | `userByEmail(email:)` | same |
| `node(nodeId:)`, `nodeId: ID!` | same | same |
| `user(nodeId:)` | `userByNodeId(nodeId:)` with `schema.node_id_fields: true` | same |
| `allUsersList`, `postsByAuthorIdList` (`simpleCollections: "both"`) | the same with `schema.simple_lists: true` | `usersList`, `postsList` |
| forward relation `userByAuthorId` | `userByAuthorId` | `author` |
| backward relation `postsByAuthorId` | `postsByAuthorId` | `posts` |
| backward relation over a unique foreign key `profileByUserId` (an object) | `profilesByUserId` (a connection); `profileByUserId` with `schema.single_relations: true` | `profiles`; `profile` with `schema.single_relations: true` |
| mutation `createUser`, `updateUserById`, `deleteUserById` | `createUser`, `updateUserById`, `deleteUserById` | `createUser`, `updateUser`, `deleteUser` |

- **The default naming is PostGraphile v4's.** The opt-in `simple_names`
  plugin gives names like `@graphile-contrib/pg-simplify-inflector`'s:
  a forward relation over a single `_id` / `Id` column is named after the
  column (`author_id` → `author`, other keys keep `userByAuthorId`), and a
  backward relation is the plural child table (`posts`) when the child has
  exactly one foreign key to the parent.
- **Names never depend on collisions.** A relation whose name is already a
  field of its type is a schema build error, as in PostGraphile: rename it
  with `@fieldName` / `@foreignFieldName` on the constraint. A payload's
  forward relation named like a payload field (`query`, the row, the edge)
  is left out of that payload.
- **Backward relations over a unique foreign key are connections by
  default.** When the referencing columns are a primary key or unique
  constraint, PostGraphile exposes the one possible row as a nullable object.
  Set `schema.single_relations: true` for the same shape
  ([Relations to a single row](filtering.md#relations-to-a-single-row));
  without it clients read `profilesByUserId { nodes { … } }` and filter
  through `some`.
- **Filter types** are `<Type>Filter` with `<Scalar>Filter` operator types
  (`StringFilter`), and order-by enums are `<Types>OrderBy` with
  `<COLUMN>_ASC|_DESC` values, `PRIMARY_KEY_ASC|_DESC` and `NATURAL`. The
  primary key is appended to every `orderBy` as the tiebreaker, so `NATURAL`
  is the primary-key order, not the table's physical one. `orderBy` arguments
  declare no default value.
  Related-column ordering uses `USER_BY_AUTHOR_ID__EMAIL_ASC` (forward) and
  `POSTS_BY_AUTHOR_ID__TITLE_DESC` (backward); aggregate ordering
  `POSTS_BY_AUTHOR_ID__COUNT_DESC` (pg-aggregates uses a single underscore).
- **Existence filters** are `<relation>Exists` in both directions
  (`userByAuthorIdExists`, `postsByAuthorIdExists`), where connection-filter
  uses `…Exist` on backward relations.
- **Reference arguments** live in one argument, `near: <Type>NearInput`, one
  field per column: `near: {location: "POINT(-0.12 51.5)"}` for PostGIS
  distance ordering and `<field>Distance`, and the same argument for trigram,
  pgvector, cube and earthdistance references. A distance or similarity
  ordering without its reference is an error.
- Enum types, composite types, domains, ranges, intervals and PostGIS
  `GeoJSON` follow PostGraphile's shapes (`IntRange`, `Interval`, a scalar named
  after the domain). See [domains.md](domains.md), [interval.md](interval.md),
  [contrib.md](contrib.md) and [postgis.md](postgis.md).
- Rename anything you need with the `@name` smart tag, as in PostGraphile.
- V5 changed several default names relative to v4. Compare against your v5
  schema with the diff above rather than assuming the v4 table.

## Queries and pagination

Maps directly: Relay connections (`nodes`, `edges { cursor node }`,
`pageInfo`, `totalCount`), `first`/`last`/`before`/`after`/`offset`, the
`condition` argument (equality only), `orderBy` lists, `distinctOn`, and
`Node` / `node(nodeId:)`.

Differences:

- **Pages are bounded.** A connection with neither `first` nor `last` returns
  at most `limits.max_page_size` rows (100 by default), and `first` or `last`
  above it is an error. PostGraphile returns every row unless you set a limit.
  Raise `limits.max_page_size` or paginate clients.
- **`SETOF <table>` functions are lists by default**, with `first` and
  `offset`. Set `schema.function_connections: true` (or tag a function
  `@connection`) for PostGraphile's connections; they take `filter` but no
  `last`, `before` or `orderBy`. See [Set-returning functions](functions.md).
- **Cursors and `nodeId` are pdbq's own** (`base64(["Type", pk...])`, keyset
  backed). A `nodeId` or cursor a client stored from PostGraphile does not
  decode; clients must refetch.
- **Only indexed columns are filterable and orderable** by default
  (`filters.indexed_only: true`, with `filters.allow_columns` and the
  `@filterable` tag as exceptions). An unindexed column does not appear in
  `<Type>Filter`, `<Type>Condition` or `<Types>OrderBy`, so schemas never
  invite a sequential scan. Set `filters.indexed_only: false` for PostGraphile's
  behavior. See [filtering.md](filtering.md).
- **The filter surface is built in.** It stands in for
  `postgraphile-plugin-connection-filter` (operator names such as `equalTo`,
  `distinctFrom`, `in`, `likeInsensitive`, `startsWith`, plus `and` / `or` /
  `not`) and `postgraphile-plugin-connection-filter-postgis`; the `advanced_filters` plugin,
  on by default, adds relation and computed-column filters. Check the operator
  names your clients use against the generated `*Filter` types.
- Depth and cost are limited per operation (`limits.max_depth`,
  `limits.max_cost`), so you do not need a complexity-limit plugin.
- Aggregates are the `@graphile/pg-aggregates` shapes, **opt-in** with
  `aggregates.enabled: true` or the `@aggregates` tag
  ([aggregates.md](aggregates.md)). The `_TRUNCATED_TO_WEEK`, `_MONTH` and
  `_YEAR` groupings that its README adds with a plugin are built in.

## Mutations

Maps directly: `create`, `update` and `delete` per table (gated by the role's
privileges), upsert by unique key, `clientMutationId`, the payload fields
`query`, `<row>Edge(orderBy:)` and the row's forward relations, and
`deleted<Type>NodeId` on delete payloads. Volatile functions are mutations
with PostGraphile's payload naming; stable and immutable functions are queries
and computed columns.

The table mutations take v4's shapes: one `input` argument with
`clientMutationId`, the key fields and the row values.

| Area | PostGraphile v4 | pdbq |
|---|---|---|
| create | `createUser(input: {clientMutationId, user: UserInput!})` | the same |
| update | `updateUserById(input: {clientMutationId, id, userPatch: UserPatch!})` | the same; `updateUserByEmail(input: {email, userPatch})` per unique key |
| delete | `deleteUserById(input: {clientMutationId, id})` | the same |
| upsert | `postgraphile-upsert-plugin` | `upsertUserByEmail(input: {clientMutationId, user: UserInput!})` per settable key |
| `nodeId`-keyed | `updateUser(input: {nodeId, userPatch})`, `deleteUser(input: {nodeId})` | `updateUserByNodeId`, `deleteUserByNodeId` with `schema.node_id_fields: true` ([Fields keyed by nodeId](mutations.md#fields-keyed-by-nodeid)); with `simple_names`, `updateUser` / `deleteUser` are the by-primary-key mutations |
| bulk | not generated | `createManyUsers(input: {users})`, `updateManyUsers(input: {filter, userPatch})`, `deleteManyUsers(input: {filter})` |
| nested | `postgraphile-plugin-nested-mutations` | the `nested_mutations` plugin, similar shapes, **experimental** ([compatibility.md](compatibility.md#experimental-features)) |

- Payload relations have the row type's relation names (`userByAuthorId`).
- Every mutation runs inside a transaction; there is no `transactions.mutations`
  switch.
- `@arg0variant` is not supported: a function's row argument takes
  `UserRowInput`, with every readable column, where v4 takes `UserInput`
  (see [mutations.md](mutations.md#function-arguments)).

## Smart comments

The `smart_comments` plugin reads the same `COMMENT` syntax. Supported tags:
`@omit` (with actions `read`, `create`, `update`, `delete`, `all`, `many`,
`filter`, `order`, `aggregates`), `@name`, `@fieldName`, `@resultFieldName`, `@deprecated`,
`@primaryKey`, `@unique`, `@foreignKey`, `@enum`, `@enumName`, `@notNull`, `@nullable`,
`@filterable`, `@sortable`, plus pdbq's own `@aggregates`, `@contract`,
`@anyelement` and `@anycompatible`. The full list is in
[smart-comments.md](smart-comments.md).

- **`@omit read` is stricter.** It also removes the column from filters,
  `condition`, `orderBy`, `distinctOn` and aggregates, and a key containing it
  no longer generates lookups, by-key mutations, cursors or `nodeId`. In
  PostGraphile the column stays filterable, which lets a client bisect hidden
  values. This is deliberate.
- **`@foreignKey` works on composite types** as in PostGraphile, forward
  only: the composite's object type gets the relation field.
- **Computed columns with defaulted arguments** can be filtered and ordered
  by, always with the defaults; see
  [Computed columns](filtering.md#computed-columns).
- **On a column, `@filterable` and `@sortable` are one tag**: either admits
  the column past the indexed-only policy for filtering and ordering
  together. On foreign keys and computed columns, in `advanced_filters`'
  opt-in modes, `@filterable` admits the filter surface and `@sortable` the
  orderBy surface.
- **`@behavior` is a small subset.** pdbq reads the V5 tokens `-select`,
  `-insert`, `-update`, `-delete`, `-filterBy` and `-orderBy` (mapped to the
  `@omit` actions), `-*` (a bare `@omit`, which later `+` tokens do not
  undo), `+filterBy` and `+orderBy` (as `@filterable` and `@sortable` in the
  opt-in modes), `+*` on an `@enum` table (which stays readable),
  `±contract:<name>` and the aggregates tokens
  (`±aggregates`, ...); the pre-V5 `-filter` / `-order` still work with a
  deprecation warning. Other V5 behaviors are ignored with a build-time
  warning, as are unknown `@omit` actions. Tags not listed above
  (`@simpleCollections`, `@hasDefault`, `@arg0variant`, ...) have no effect.

## Authentication and authorization

Maps directly: a bearer JWT with a role claim, `SET LOCAL ROLE` per request,
claims in transaction-local settings readable with `current_setting(...)`,
`jwt_type` minting (set `auth.mint_type` to a composite type, as with
`--jwt-token-identifier`), and an anonymous role.

| PostGraphile v4 | pdbq |
|---|---|
| `--jwt-secret` | `auth.jwt.secret` (or `auth.jwt.secret_file`, `auth.jwt.jwks_url`) |
| `--jwt-verify-audience` | `auth.jwt.audience` |
| `--jwt-verify-issuer` | `auth.jwt.issuer` |
| `--jwt-token-identifier` | `auth.mint_type` |
| `--default-role` | `roles.anonymous` for requests without a token, `roles.default` for tokens without a role claim |
| `pgSettings` function (claims as settings) | `claims.prefix` (default `jwt.claims`) |
| `pgSettings` function (request headers, fixed values) | `request_settings.headers`, `request_settings.static` ([rls.md](rls.md#request-settings)) |
| `pgSettings` function (computed values) | a `RequestHook` Go plugin adding to `op.Settings` ([plugins.md](plugins.md)) |

Differences to plan for:

- **Claim settings are `jwt.claims.*`**, PostGraphile's namespace, so policies
  that read `current_setting('jwt.claims.user_id', true)` work as they are.
  Set `claims.json_setting: request.jwt.claims` to also get one JSON object
  (PostgREST and Supabase policies).
- **Tokens must carry `exp`.** A token without it is rejected. Algorithms are
  HS256/384/512 with a secret, or RS/ES with a JWKS URL; there is no downgrade
  from one to the other.
- **Anonymous access is opt-in.** With `roles.anonymous` empty (the default), a
  request without credentials is a `401`. Set `roles.anonymous: <role>` to
  match PostGraphile's `--default-role` behavior for anonymous callers.
- **Introspection runs as the connection role**, and only tables it can reach
  are generated (like `ignoreRBAC: false`). Make the login role a member of the
  request roles with `INHERIT`, as in
  [Secure setup](quickstart.md#secure-setup). On PostgreSQL 16 and later the
  inherit flag is recorded per membership when the role is granted, so
  `ALTER ROLE ... INHERIT` does not change existing grants: re-run
  `GRANT <request role> TO <login role> WITH INHERIT TRUE`. Alternatively dump a schema cache
  as a privileged role and boot from it ([caching.md](caching.md)).
- `roles.allowed` pins which roles a token may name; set it in production.
- Details are in [rls.md](rls.md).

## Subscriptions and live queries

| PostGraphile v4 | pdbq |
|---|---|
| `--simple-subscriptions` (`listen(topic:)`) | `subscriptions.enabled: true`; the default topic prefix is `postgraphile:`, so `pg_notify('postgraphile:' \|\| topic, ...)` keeps working ([subscriptions.md](subscriptions.md)) |
| `--live` | `live.enabled: true` ([live.md](live.md)), **experimental** |
| `@graphile/subscriptions-lds` | not applicable: pdbq finds the tables a live query read with `EXPLAIN` and installs per-table notification triggers |
| `pgSubscriptionAuthorizationFunction` | not supported; every event is resolved under the subscriber's own identity |

Transport is the `graphql-transport-ws` protocol. `@defer` and `@stream` are
also available, opt-in and experimental ([incremental.md](incremental.md)).

## Extensibility

PostGraphile plugins (`makeExtendSchemaPlugin`, `makeWrapResolversPlugin`,
`makeAddInflectorsPlugin`, Graphile Build hooks) have no direct equivalent: pdbq
has no resolvers. Prefer these, in order:

1. **SQL.** A `STABLE` function is a query field or a computed column; a
   `VOLATILE` function is a mutation. This covers most `makeExtendSchemaPlugin`
   uses.
2. **Smart comments** for naming, hiding and relations.
3. **Views** with `@primaryKey` and `@foreignKey` for custom shapes.
4. **Go plugins** (`CatalogHook`, `InflectionHook`, `SchemaHook`, `CompileHook`,
   `RequestHook`) compiled into your own binary. The Go API is
   **experimental**, and some helpers a third-party plugin needs are internal
   today ([plugins.md](plugins.md)).

## Errors

Every pdbq error carries `extensions.code` from one closed vocabulary
([errors.md](errors.md)). Database errors are `pg:<SQLSTATE>`
(`pg:23505`), whatever `errors.detail` says. PostGraphile v4 adds the
SQLSTATE only through `extendedErrors` / `--extended-errors` (`errcode`),
so a client that reads `errcode` reads `extensions.code` instead and strips
the `pg:` prefix. pdbq's own failures have names: `not_found` for a keyed
update or delete that matched no row, `cost_exceeded`, `depth_exceeded`,
`graphql_validation_failed` and so on. Requests pdbq cannot execute get a
non-`200` status with the same JSON body (`401 auth_required`,
`403 role_not_allowed`, `413 body_too_large`, `504 timeout`). Apollo APQ
clients get the standard `PersistedQueryNotFound` and
`PersistedQueryNotSupported` messages.

## Operations

| PostGraphile | pdbq |
|---|---|
| `--connection` / `DATABASE_URL` | `database.url` (`PDBQ_DATABASE_URL`) |
| `--schema` | `schema.schemas` |
| `--port` | `server.addr` |
| `--graphiql` / `--enhance-graphiql` | `server.graphiql` |
| `--disable-introspection` / `--no-introspection` | `server.introspection: false` |
| `--cors` | `server.cors_origins` |
| `--max-pool-size` | `database.max_conns` |
| `--body-size-limit` | `limits.max_body_bytes` |
| `--extended-errors` | `errors.detail: dev` (`strict` hides all database messages) |
| `--watch` | `watch.enabled` (development only) |
| `--export-schema-graphql` | `pdbq schema print` |
| `--write-cache` / `--read-cache` | `pdbq schema dump` and `schema.cache_path`; `pdbq schema check` is a CI drift gate |
| `--persisted-queries` | `persisted_queries.*` ([configuration.md](configuration.md)) |
| `/metrics` via a plugin | `metrics.enabled` (Prometheus, [metrics.md](metrics.md)) |

pdbq is one static Go binary or a distroless container image; `GET /healthz` and
`GET /readyz` are the probes. There is no Grafast plan introspection; use
`pdbq query --print-sql` to see the one statement each root field compiles to
(`pdbq query` runs a document without a server, as the connection role or,
with `--role` and `--claims`, under a request's identity). Configuration is strict:
unknown YAML keys and misspelt `PDBQ_*` variables are errors that suggest the
closest key.

## Migration order

1. Run pdbq next to PostGraphile against the same database, with
   `filters.indexed_only: false` and `schema.single_relations: true`, and diff
   the two schemas.
2. Set `auth`, `roles` and `claims` to match your tokens, and check one policy
   per role end to end ([quickstart](quickstart.md#secure-setup)).
3. Decide on naming: keep v4's names (the default), or enable
   `simple_names` if your clients used pg-simplify-inflector. Mutation
   call sites keep v4's shapes; only `nodeId`-keyed mutations (renamed, with
   `schema.node_id_fields`) and function row arguments (`UserRowInput`) need
   changes.
4. Tighten: restore `filters.indexed_only: true` and add the indexes your
   clients' filters need, or opt columns in with `@filterable`.
5. Set page sizes (`limits.max_page_size`), cost and depth limits, and
   `server.introspection: false` in production.
6. Switch traffic. Stored `nodeId` and cursor values will not decode, so refetch.
