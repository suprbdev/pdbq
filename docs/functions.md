# Set-returning functions

A stable or immutable function returning `SETOF` something is a field on
`Query`, or a computed column when its first argument is a table's row type.
It is a **list** by default, and can be a **connection** when it returns rows
of an exposed table. (A volatile one is a custom mutation: see
[Mutations](mutations.md).)

## Lists

```graphql
searchPlaces(q: String, first: Int, offset: Int): [Place!]!
```

`first` and `offset` page the rows the function returns, in the function's own
order: they become `LIMIT` and `OFFSET` around the call, not parameters of the
function. Every set-returning function has them, whatever it returns (rows,
composites, scalars). `first` above `limits.max_page_size` is an error (code
`page_size_exceeded`), and without `first` the list holds at most
`limits.max_page_size` items.

The [cost estimate](configuration.md) multiplies the list's selection by
`first`, or by `limits.max_page_size` without it.

### Truncated lists

When a list without `first` is cut at `limits.max_page_size`, the response
says so in its `extensions`:

```json
{
  "data": { "samplePoints": ["..."] },
  "extensions": { "truncated": [{ "path": ["samplePoints"], "limit": 100 }] }
}
```

The [plain lists](filtering.md#plain-lists) of tables are reported the same way.

There is one entry per cut list. `path` is its response path, with aliases and
list indexes, like an error's. A list that ends exactly at the limit is not
reported, nor is one whose size the request chose with `first`. The result
lists of custom mutations are reported the same way. With `@defer` or
`@stream`, the payload that delivers a list reports it.

## Connections

`schema.function_connections: true` declares every function returning `SETOF`
an exposed table as a connection, root functions and computed columns alike:

```graphql
searchPlaces(
  q: String
  first: Int
  offset: Int
  after: Cursor
  filter: PlaceFilter
): PlaceConnection!
```

It is off by default because it changes the type of existing fields. To
switch one function at a time, tag it with a smart comment, which overrides
the setting in both directions and works with the `smart_comments` plugin
disabled:

```sql
COMMENT ON FUNCTION search_places(text) IS '@connection';
COMMENT ON FUNCTION nearby_places(geometry) IS '@connection off';
```

- **Order.** Rows keep the function's order; there is no `orderBy`.
- **Paging.** `first`, `offset` and `after` page forward; there is no `last`
  or `before`. A cursor is the row's position in the filtered result, not its
  key, so rows inserted before it between two requests shift the next page.
  Cursors of the table's own connection are rejected (`invalid_cursor`).
- **`filter`** is the table's generated filter, applied to the rows the
  function returned, before paging and counting.
- **`totalCount`** and the [aggregates](aggregates.md) cover every filtered
  row, so they run the function to the end. The function is still called
  once. `pageInfo` reads only one row past the page.
- **Truncation** is not reported in `extensions`: `pageInfo.hasNextPage` says
  whether there is more.

Functions returning scalars, composites or `RETURNS TABLE` records stay lists.
A composite can still lead to a table row, for example to pair a row with a
search score: see
[`@foreignKey` on composite types](smart-comments.md#composite-types-comment-on-type).

## Parameters named like a paging argument

A function's own parameter always wins. When one is named `first` or
`offset`, a list has neither paging argument. When one is named `first`,
`offset`, `after` or `filter`, a function that would be a connection stays a
list, with a warning at startup. Rename the parameter to get the paging
arguments.
