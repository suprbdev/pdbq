# Filtering & ordering

Every table gets a `<Type>Filter` input with `and` / `or` / `not`
combinators plus one field per filterable column, typed by a scalar operator
input named after the column's GraphQL type (`StringFilter`, `IntFilter`,
`BigIntFilter`, `DatetimeFilter`, `<Enum>Filter`, `StringListFilter`,
`JSONFilter`, `GeoJSONFilter`, …) with an operator set matching the Postgres
type. A table whose `<Type>Filter` would share its name with one of these
inputs (a table `strings`, say) fails the schema build; rename it with
`@name`.

| Postgres type | Operators |
|---|---|
| all scalars | `equalTo notEqualTo distinctFrom notDistinctFrom in notIn isNull lessThan lessThanOrEqualTo greaterThan greaterThanOrEqualTo` |
| text/citext | + `like likeInsensitive includes includesInsensitive startsWith startsWithInsensitive endsWith endsWithInsensitive equalToInsensitive` |
| arrays | `equalTo notEqualTo distinctFrom notDistinctFrom contains containedBy overlaps isNull` |
| json/jsonb | `equalTo distinctFrom notDistinctFrom contains containedBy containsKey pathExists pathMatch isNull` |
| enums | scalar set, with GraphQL enum values |
| PostGIS geometry/geography | spatial set only (`bboxIntersects intersects within dwithin` …) — see [PostGIS](postgis.md) |
| `tsvector`, `hstore`, `ltree`, ranges/multiranges, `inet`/`cidr`; text with `pg_trgm`, `unaccent` or `fuzzystrmatch`; `int4[]` with `intarray` | type-specific sets (`matches`, `containsKey`, `descendantOf`, `overlaps`, `containedBy`, `similarTo`, `unaccentIncludes`, `soundexEqualTo`, `matchesQueryInt` …) plus `_RANK_`/`_SIMILARITY_`/`_LEVENSHTEIN_DISTANCE_` ordering and `<field>Nlevel`/`<field>Value`/`<field>Icount` filters — see [Contrib types](contrib.md) |
| pgvector `vector`/`halfvec`/`sparsevec` (and `bit`/`varbit` distances) | `isNull`, `<distance>LessThan` thresholds on allowlisted columns, plus `_L2_DISTANCE_`/`_COSINE_DISTANCE_`/… ordering against the column's [`near:` reference](contrib.md#references-the-near-argument) — see [pgvector](contrib.md#pgvector) |

Every operand is a bind parameter — the SQL text never varies with input
values (fuzz-tested invariant).

### Comparing with NULL

`notEqualTo` follows SQL: a row whose column is `NULL` matches neither
`equalTo` nor `notEqualTo`, nor the `not` of either. `distinctFrom` and
`notDistinctFrom` treat `NULL` as an ordinary value, as `IS DISTINCT FROM`
does, on every type that has `equalTo`:

| Filter | Rows with `NULL` |
|---|---|
| `{mood: {notEqualTo: HAPPY}}` | left out |
| `{mood: {distinctFrom: HAPPY}}` | match |
| `{not: {mood: {equalTo: HAPPY}}}` | left out |
| `{not: {mood: {notDistinctFrom: HAPPY}}}` | match |

An index on the column serves `notDistinctFrom` as it serves `equalTo`. A
`null` operand is ignored, as for every operator: use `isNull` to find
`NULL`s.

### Text operators

| Operator | SQL | Operand |
|---|---|---|
| `like`, `likeInsensitive` | `LIKE $1`, `ILIKE $1` | a pattern: `%` any run, `_` one character, `\` escapes |
| `includes`, `includesInsensitive` | `LIKE`, `ILIKE` with `%value%` | literal text |
| `startsWith`, `startsWithInsensitive` | `LIKE`, `ILIKE` with `value%` | literal text |
| `endsWith`, `endsWithInsensitive` | `LIKE`, `ILIKE` with `%value` | literal text |
| `equalToInsensitive` | `lower(col) = lower($1)` | literal text |

Operators that take literal text escape `%`, `_` and `\`, so
`includesInsensitive: "100%"` finds that text and nothing else. Use them, not
`like`, for what a user typed. Negate them with `not`.

On a `text` column a
[`pg_trgm`](https://www.postgresql.org/docs/current/pgtrgm.html) index
(`USING gin (title gin_trgm_ops)`) serves all of them except
`equalToInsensitive`, which an index on `lower(col)` serves. That index does not
make the column filterable under `filters.indexed_only`; see
[The indexed-only policy](#the-indexed-only-policy).

On `citext` columns every text operator ignores case, so the `Insensitive` forms
match the same rows as the plain ones.

`pathExists` (`@?`) and `pathMatch` (`@@`) take a
[SQL/JSON path](https://www.postgresql.org/docs/current/functions-json.html#FUNCTIONS-SQLJSON-PATH)
string, e.g. `{settings: {pathMatch: "$.theme == \"dark\""}}`.

`json` columns are cast to `jsonb` in filters, `condition`, `orderBy` and
`distinctOn`, since `json` has no comparison operators. An index serves such a
filter only when it is on the cast expression, e.g.
`USING gin ((settings::jsonb))`.

PostgreSQL has no equality operator for `xml`, `point`, `polygon`, `jsonpath`,
`refcursor` and `pg_snapshot` either, and its `=` on `box`, `circle` and `path`
compares their size. These columns compare by their text form. The operand is
read as the type first, so `"(1, 2)"` finds the point that PostgreSQL writes
`(1,2)`. They and `lseg`, `line` and `xid` also sort by their text form.
`lessThan` and the like compare the area of a `box` or `circle`, the length of an
`lseg` and the number of points of a `path`, as in PostgreSQL.

The text operators match the text form of any other type typed as `String`
(`macaddr`, `bit`, `point`, …) as PostgreSQL writes it.

Note that these two operators execute a **caller-supplied jsonpath
expression** against the column's data. The value is a bind parameter (no SQL
injection), but an expensive path — e.g. `like_regex` with a pathological
pattern over large jsonb values — can burn CPU until
`database.statement_timeout` (default 25s) cuts it off. If you expose the API
to untrusted callers and don't need jsonpath filtering, remove the operators
with a smart comment (`@omit filter` on the column) or keep the statement
timeout tight.

Composite-typed and row-typed columns (a column of type `posts` or
`posts[]`) are never filterable or orderable (regardless of indexes or
`allow_columns`): they map to object types, which have no scalar operator
set.

```graphql
{
  allUsers(filter: {
    and: [
      {mood: {in: [HAPPY, OK]}}
      {or: [{email: {endsWith: "@example.com"}}, {tags: {contains: ["admin"]}}]}
      {not: {settings: {containsKey: "banned"}}}
    ]
  }) { nodes { email } }
}
```

An empty filter object (`{}`, or one whose fields are all `null`) matches
every row. An `or` list containing one therefore matches every row too, and
an `and` list ignores it.

## Relations to a single row

When the columns of a foreign key are themselves a primary key or a unique
constraint, at most one row can reference a parent: the usual layout of
profiles, extension tables and cached per-row values.

```sql
create table profiles (user_id int primary key references users, bio text);
```

By default the backward relation is a connection like any other
(`profilesByUserId { nodes { bio } }`). With `schema.single_relations: true`
it is a nullable object with a singular name, as in PostGraphile, and its
filter takes the child's filter without `some` / `none` / `every`:

```graphql
{
  allUsers(
    filter: {profileByUserId: {bio: {startsWith: "a"}}}
    orderBy: [PROFILE_BY_USER_ID__BIO_ASC]
  ) {
    nodes { email profileByUserId { bio } }
  }
}
```

- The key must have exactly the foreign key's columns, in any order. A unique
  index without a constraint (partial ones included), a `WITHOUT OVERLAPS` key
  and a `PERIOD` foreign key do not count: those relations stay connections.
  A logical `@primaryKey` or `@unique` smart comment does count.
- `profileByUserIdExists` works as on every relation. To match users without
  a matching profile, wrap the filter in `not`.
- With [`simple_names`](plugins.md) the name is the singular table name
  (`profile`) when the child has one foreign key to the parent.
  `@foreignFieldName` sets the exact name in either form.
- `@omit many` hides the relation in either form.
- The relation has no relational [aggregates](aggregates.md), and
  `limits.max_cost` counts it as one row, so `@costMultiplier` has no effect
  on it.
- Nested mutation inputs follow the new name; their operations still take
  lists.
- A unique foreign key from a table to itself gives both directions the same
  default name (`stepByNextId`), which is a schema build error: name the
  backward one with `@foreignFieldName`. `simple_names` avoids the clash when
  the column ends in `_id`.

The setting changes existing fields, so it is off by default. Turn it on when
clients can move from `profilesByUserId { nodes { … } }` to `profileByUserId { … }`.

## The condition shorthand

Every table also gets a `<Type>Condition` input — the zero-ceremony
equality variant of the filter. One field per filterable column, typed as
the column's plain input type; every provided field must equal its value
and all fields are ANDed. An explicit `null` matches SQL `NULL`
(`IS NULL`).

```graphql
{
  allPosts(condition: {authorId: 1, title: "Hello"}) { nodes { id } }
}
```

`condition` and `filter` can be passed together; their conditions are
ANDed. The condition surface follows the same column policy as the filter
(indexed-only, `allow_columns`, `@omit filter` smart comments).

## The indexed-only policy

By default **only columns covered by an index** (leading column, plus PK and
unique-constraint columns) are filterable and orderable. An unindexed column
simply does not appear in `<Type>Filter` / `<Types>OrderBy`, so accidental
sequential-scan APIs cannot be built.

Loosen it globally or per column:

```yaml
filters:
  indexed_only: true
  allow_columns:
    public.posts: [published]   # extra columns despite the policy
```

or `filters.indexed_only: false` to expose everything.

## Ordering & pagination

`orderBy` takes a list of `<COLUMN>_ASC|_DESC` enum values; the primary key
is always appended as a tiebreaker so pagination is stable.

Two more kinds of value name no column, as in PostGraphile:

- `PRIMARY_KEY_ASC` and `PRIMARY_KEY_DESC` sort by every column of the primary
  key. They replace the tiebreaker, so `[TITLE_DESC, PRIMARY_KEY_DESC]` breaks
  ties by descending key. A table without a primary key, or with
  `@omit order` on one of its columns, does not have them.
- `NATURAL` adds no ordering: `[NATURAL]` is the order without `orderBy`, which
  is the primary key ascending.

Every collection is a Relay connection (`nodes`, `edges { cursor node }`,
`totalCount`, `pageInfo`) paginated with `first`/`last`/`offset`/`before`/
`after`. Cursors are keyset-backed: a cursor is the row's `nodeId`
(base64 of `["Type", pk...]`), and `after`/`before` compile to index-friendly
lexicographic predicates anchored on that row under the current `orderBy` —
no `OFFSET` scans. Tables without a primary key fall back to offset-backed
cursors (and have no `nodeId`). Notes:

- `first` + `last` combined is rejected; `offset` cannot combine with
  `last`/`before`.
- A cursor stays decodable if `orderBy` changes, but the page is then
  relative to the anchor row under the *new* order.
- If the anchor row was deleted: with an ordering entirely on primary-key
  columns (including the default order) pagination continues past where the
  row used to be; an ordering involving other columns needs the anchor row's
  values, so the page comes back empty.
- When the leading `orderBy` column is `NOT NULL` and btree-indexed, a page
  deep into the order costs about the same as the first: the predicate
  bounds an index range scan on that column. A nullable leading column
  (NULLs sort last) cannot bound the scan, so deep pages over it read the
  index from its start.
- `hasNextPage`/`hasPreviousPage` are exact in the direction being paginated
  (one extra row is fetched); the opposite side reflects the supplied
  cursors.

## Plain lists

Clients that read a bounded list and need neither cursors nor `totalCount` can
do without the `nodes` wrapper. `schema.simple_lists: true` adds a plain list
next to every connection of a table's rows, at the root and on relations:

```graphql
{
  allUsersList(first: 10, orderBy: [EMAIL_ASC]) {
    email
    postsByAuthorIdList(filter: {title: {startsWith: "a"}}) { title }
  }
}
```

- The name is the connection's plus `List`, so it follows `simple_names`
  (`usersList`, `postsList`) and `@foreignFieldName`.
- It takes the connection's `first`, `offset`, `orderBy`, `distinctOn`,
  `filter`, `condition` and `near`, and returns `[User!]!` in the same order.
  There is no `last`, `before` or `after`.
- `first` above `limits.max_page_size` is an error. Without `first` the list
  is cut at that limit, and the response names it in
  [`extensions.truncated`](functions.md#truncated-lists).
- `limits.max_cost` counts it like the rows of the connection:
  `first`, or `limits.max_page_size` without it, times the selection, and
  `@costMultiplier` applies.
- What hides the connection hides the list: `@omit all`, `@omit read`,
  `@omit many` and contracts.

The setting covers the whole schema. The `@list` smart comment turns lists on
for one table (its root list and every relation returning its rows) or one
foreign key, and `@list off` turns them off. A foreign key's tag wins over its
table's, and either over the setting. Both work with the `smart_comments`
plugin disabled:

```sql
COMMENT ON TABLE activity IS '@list';
COMMENT ON CONSTRAINT posts_author_id_fkey ON posts IS '@list off';
```

Connections stay as they are. A list whose name another field of its type
already has is a schema build error.

## Relational ordering

With the `advanced_filters` plugin (on by default), each `<Types>OrderBy`
enum also carries one-level relational values named
`<RELATION>__<COLUMN>_ASC|_DESC` — a double underscore separates the relation
from the column, as it does in every relational value (the
[aggregates](aggregates.md#ordering-by-related-aggregates) ones are
`<RELATION>__COUNT_ASC`, `<RELATION>__SUM_<COLUMN>_DESC`, …):

```graphql
{ allPosts(orderBy: [USER_BY_AUTHOR_ID__EMAIL_ASC]) { nodes { title } } }   # forward
{ allUsers(orderBy: [POSTS_BY_AUTHOR_ID__TITLE_DESC]) { nodes { email } } }  # reverse
```

- **Forward** (FK on the ordered table): rows sort by the referenced parent
  row's column, compiled as a correlated scalar subquery.
- **Reverse** (FK pointing back at the ordered table): rows sort by an
  aggregate over the referencing rows — `MIN(column)` for `_ASC` values,
  `MAX(column)` for `_DESC` (the lowest or highest value for types that have
  neither, such as `boolean`, `uuid` and `jsonb`). Rows with no related row yield `NULL`
  (PostgreSQL default: last under `ASC`, first under `DESC`). A forward
  temporal (`PERIOD`) foreign key aggregates the same way, since a child can
  reference several parent rows (see [Temporal keys](temporal.md)).

The related table's columns pass through the same
[indexed-only policy](#the-indexed-only-policy) as its own `orderBy` enum,
`@omit order` on the FK comment removes the values, and keyset cursor
pagination works under relational orderings (the anchor row's value is
re-evaluated by subquery). Disable with
`plugins.settings.advanced_filters.relation_order: false`.

## Computed columns

With the `advanced_filters` plugin (on by default), a
[computed column](functions.md) can be filtered and ordered by like a
column: `postCount: {greaterThan: "5"}`, `orderBy: [POST_COUNT_DESC]`. The
function must be stable or immutable, return one scalar or enum value, and
take nothing but the row without a default:

```sql
CREATE FUNCTION app.posts_excerpt(p app.posts, len int DEFAULT 80) RETURNS text …;
```

**Filters and orderings always use the defaults**, not the arguments given
to the selected field: `allPosts(orderBy: [EXCERPT_ASC]) { nodes {
excerpt(len: 3) } }` orders by the 80-character excerpt. Give the function a
default that suits comparison, or write a second one.

A function with an overload that can also be called with the row alone is
left out, since PostgreSQL would reject the call as ambiguous. Computed
filters are not index-backed and so bypass `filters.indexed_only`; `@omit
filter` / `@omit order` on the function, or
`plugins.settings.advanced_filters.computed` and `computed_opt_in`, close
them off.

## distinctOn

`distinctOn` takes a list of `<Types>DistinctOn` column enum values and
compiles to `SELECT DISTINCT ON (...)`: one row per distinct combination,
picking the first row per group under the effective `orderBy` (the distinct
columns are moved to the front of the `ORDER BY`, keeping your direction).
`totalCount` counts distinct groups. Because de-duplication changes row
identity, `distinctOn` only supports `first`/`offset` pagination — `last`,
`before`, and keyset `after` cursors are rejected.

```graphql
{ allUsers(distinctOn: [MOOD], orderBy: [MOOD_ASC]) { nodes { mood } } }
```
