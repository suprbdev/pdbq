# CLI reference

```
pdbq serve                                run the API server
pdbq query [QUERY|-] [flags]              one-off query, JSON to stdout
pdbq schema dump|check|print              schema cache + SDL tools
pdbq config init|validate|example         configuration tools
pdbq plugins list                         registered and loaded plugins + hooks
pdbq plugins inspect DIR                  what a plugin asks for, and how to load it
pdbq tune [--goal G] [--db-cpus N] [--replicas N]   suggested server settings
```

All commands accept `--config` plus the config-path flags
(`--database.url`, `--auth.mode`, `--roles.switch`, `--roles.anonymous`,
`--database.statement_timeout`, ...).

## Identity of commands without an HTTP request

`pdbq query`, `pdbq schema dump|check|print` and `pdbq plugins list` run
without an HTTP request, so they have no credentials to verify: they load the
config, set `auth.mode: none` and `roles.switch: false` whatever the file
says, and then validate it. They therefore run as the **connection role**,
with no claims set, and work on a default config that has no JWT secret.
Point `--database.url` at a role whose privileges fit what you run; row-level
security policies for request roles do not apply unless `pdbq query` is
given `--role` (below). `pdbq serve` and `pdbq config validate` use the
configuration as written.

## pdbq query

Pipe-friendly: the query comes from the argument, or stdin with `-`/no
argument. Variables via repeatable `--var k=v` (values parsed as JSON,
falling back to plain strings) or `--vars-file file.json` (`-` = stdin).

```console
$ echo '{allUsers(first: 5) {nodes {email}}}' | pdbq query -
$ pdbq query 'query($m: Mood!){allUsers(filter:{mood:{equalTo:$m}}){nodes {email}}}' --var m='"HAPPY"'
$ jq '.data.allUsers.nodes[].email' < <(pdbq query '{allUsers {nodes {email}}}')
```

Exit codes: `0` success, `1` transport/config error, `2` the response
contained GraphQL errors — so scripts can distinguish "down" from "bad
query". The pool and the other resources are closed before the process
exits in every case.

### --role and --claims

By default `pdbq query` runs as the connection role without claims. Two
flags give it a request's identity, so you can check what a role sees under
row-level security:

- `--role <name>` runs the operation as that role (`SET LOCAL ROLE`, in a
  transaction). The name must be an assumable role name, the same rule as for
  requests: `[A-Za-z0-9_]+`, not `none`, `public` or `pg_*`. `roles.allowed`
  does not apply, because the person running the CLI already holds the
  connection credentials. The connection role must be a member of the role.
- `--claims '<json object>'` sets claims exactly like a request's verified
  claims: one `claims.prefix` setting per claim
  (`current_setting('jwt.claims.user_id', true)` by default) and, with
  `claims.json_setting`, the whole object as one JSON setting.

```console
$ pdbq query '{allPosts {totalCount}}' --role app_user --claims '{"user_id": 1}'
```

Neither flag changes the `--print-sql` output: identity is applied by
separate transaction-local statements, not by the compiled SQL.

### --print-sql

`--print-sql` prints the compiled SQL statement (one per root field) and its
parameter list instead of executing the query. All other flags work the same —
variables are still coerced and land in the parameter list, so what you see is
exactly what would run:

```console
$ pdbq query '{allUsers(first: 2) {nodes {email}}}' --print-sql
-- field: allUsers
SELECT json_build_object(...) AS data FROM ...
-- args: [2]
```

A custom mutation whose payload reads tables compiles to two statements (see
[What the payload sees](mutations.md#what-the-payload-sees)): the second
follows the first under a `-- then:` line, and reads the first one's result
as `$1`, so its parameter list starts at `$2`.

Nothing is executed — mutations are safe to inspect this way. Combined with
`--schema.cache_path` it needs no database connection at all. Introspection
root fields (`__schema`, `__type`) are resolved in memory and produce no SQL,
so they are omitted from the output.

## pdbq schema

```console
$ pdbq schema dump -o schema.cache   # introspect + write versioned cache
$ pdbq schema check --cache schema.cache   # exit 1 on drift (CI gate)
$ pdbq schema print                  # generated SDL to stdout
$ pdbq schema print --json           # introspection-format JSON (codegen tooling)
$ pdbq schema print --contract public  # the schema of one configured contract
```

`print --json` runs the standard introspection query in-process and emits the
spec-shaped `{"data": {"__schema": ...}}` response, ready for
`graphql-codegen`, `graphql-inspector`, and similar tools. Combined with
`--schema.cache_path` it needs no database connection.

`--contract <name>` prints the schema of a contract from the `contracts`
config list instead of the full schema (see [contracts.md](contracts.md)).

See [caching.md](caching.md) for the CI/CD patterns.

## pdbq tune

Suggests values for the settings that depend on where pdbq runs and what it
is for, each with its current value, the reason and whether it rests on
something detected, given or assumed. It reads the configuration as `serve`
does, the CPU quota and memory limit of the container, `GOMAXPROCS`, `GOGC`
and `GOMEMLIMIT`, and from the database its version, `max_connections`, the
reserved connections, the login role's connection limit, the connections in
use, `shared_buffers`, `work_mem`, `max_parallel_workers_per_gather` and `jit`.
It writes no file and changes nothing in the database.

Run it where the server runs, so that it sees the same limits:

```console
$ docker exec pdbq pdbq tune --goal throughput --db-cpus 8 --replicas 2
$ kubectl exec deploy/pdbq -- pdbq tune --db-cpus 8 --replicas 3 --format json
```

| Flag | Default | Meaning |
|---|---|---|
| `--goal` | `balanced` | `balanced`: good speed with room to spare on the database; `throughput`: most requests per second, using more memory and connections; `latency`: fast single requests, with more parallel root fields; `small`: least memory and fewest connections |
| `--db-cpus` | not given | CPU cores (vCPUs) of the database server, which PostgreSQL does not report over SQL. Without it the pool keeps its size unless the database's limits call for a smaller one |
| `--replicas` | 1 (assumed) | pdbq instances sharing the database |
| `--format` | `text` | `text`, or `json` for scripts |

It covers `database.max_conns`, `transactions.parallel_fields`,
`incremental.max_responses` (when `incremental.enabled`), `GOMAXPROCS`,
`GOGC`, `GOMEMLIMIT` and `jit`. The text output ends with the changes as a
config snippet, environment variables, and runtime parameters to add to the
query string of `database.url` (`?jit=off`), followed by warnings, for
example a pool that exceeds `max_connections` across the replicas.

The rules are estimates:

- The pool gets one connection per database CPU across all instances for
  `balanced`, 2 for `throughput`, 1.5 for `latency` and 0.5 for `small`, at
  least 2 per instance. It stays within `max_connections` less the reserved
  connections, those of other roles and a tenth (at least 3) for
  administration, shared by the instances and one more during a rolling
  update, and within the login role's connection limit.
- `transactions.parallel_fields`: 1 for `throughput` and `small`; for
  `latency` a quarter of the pool, at most 4; 2 for `balanced` with a pool of
  8 or more at `read_committed`.
- `incremental.max_responses`: a quarter of the pool, 1 for `small`.
- `GOMAXPROCS`: what the runtime and `serve` choose under a CPU quota;
  without one at most 8, and 2 for `small`.
- `GOGC` and `GOMEMLIMIT`: what `serve` sets under a memory limit of 128 MiB
  or more, `GOGC=100` for `small`.
- `jit`: off, as JIT compilation adds tens of milliseconds to short queries.

Check the result under real traffic with the pool metrics
(`pdbq_db_pool_empty_acquire_wait_seconds_total`, see
[deployment.md](deployment.md#performance-tuning)). Programs that embed pdbq
call `App.Tune`, which returns the same report (`pdbcore/tune`).

### --measure: replay your own queries

The best pool size also depends on the queries. `--measure` replays your own
operations at several settings and suggests the one that serves the goal
best, with a table of the measurements:

```console
$ pdbq tune --goal throughput --db-cpus 8 --measure ./operations/
```

**It puts load on the database: do not run it against production.** It says
so before it starts, and Ctrl-C stops it and reports what ran.

The operations come from a directory of `.graphql` files, one query
operation each, with its variables in a `.json` file of the same name
(`user.graphql`, `user.json`), from one such `.graphql` file, or from a
persisted query file (`persisted_queries.path` format, hash to document) with
the variables in `<name>.variables.json`, mapping the same hashes to
variables. A mutation or subscription is an error, and every operation runs
once before the measurement starts: one that fails stops it.

How it measures:

- The operations run in this process through the executor, on pools of their
  own whose connections set `default_transaction_read_only`, so nothing can
  write. `--role` and `--claims` set the identity, as for `pdbq query`; row
  level security changes the cost of a query.
- Pool sizes rise from half the estimate by half each step and stop once
  throughput gains less than 5% or p99 gets 50% worse. The largest pool
  tried is `--max-conns`, by default 1.5 times the estimate, so the search
  can end above the estimate as well as below it; it is lowered to what the
  database has room for and to the number of clients, as a pool larger than
  the clients cannot be busy. The output says which of these limited it.
  When an operation has several root fields, `transactions.parallel_fields`
  2 and 4 are tried at the best size.
- When only one pool size ran, or the best was the largest size tried and a
  flag kept the search below the estimate, the suggestion stays the
  estimate and a warning names the flag to raise. When the best is the
  largest size tried above the estimate, a warning says that larger pools
  may do better.
- Every run warms up first (`--warmup`, 1s), then measures for `--run-time`
  (3s). Every setting runs `--rounds` times (3), in alternating order; the
  table shows the medians and the spread between rounds. The choice is the
  smallest setting whose rounds overlap those of the best, or for `balanced`
  and `small` whose median is within 5% or 10% of the best's; for `latency`
  the same on p99, with at most 4 clients.
- `--concurrency` clients send the operations, by default twice the largest
  pool tried, at least 32 and at most 256 (at most 4 for `latency`). They
  share this
  process's CPU with pdbq, which the output states; `GOMAXPROCS`, `GOGC` and
  `GOMEMLIMIT` are fitted as `serve` fits them.
- `--max-time` (5m) bounds the whole measurement; the statement timeout of
  the configuration applies.
- The output lists the largest tables of the exposed schemas and warns when
  the largest has fewer than 10,000 rows or none was analyzed: a small test
  database gives wrong advice.

`GOGC` is not measured: the memory it costs only shows under sustained load.
`App.TuneMeasure` runs the same from Go.

## Shell completions

`pdbq completion bash|zsh|fish|powershell` prints a completion script for the
given shell. Flag values with a fixed vocabulary (`--auth.mode`,
`--errors.detail`, `--log.level`) complete too.

```console
# bash (requires bash-completion)
$ pdbq completion bash > /etc/bash_completion.d/pdbq
# zsh
$ pdbq completion zsh > "${fpath[1]}/_pdbq"
# fish
$ pdbq completion fish > ~/.config/fish/completions/pdbq.fish
```

Run `pdbq completion <shell> --help` for per-shell install notes.

## pdbq plugins list

```console
$ pdbq plugins list
smart_comments       priority=50   enabled  hooks: catalog, inflection, schema
simple_names         priority=100  disabled hooks: catalog, inflection
advanced_filters     priority=150  enabled  hooks: schema
postgis              priority=160  enabled  hooks: schema
contrib              priority=170  enabled  hooks: schema
aggregates           priority=180  enabled  hooks: schema
nested_mutations     priority=200  enabled  hooks: schema, compile
```

The status is the effective state: `disabled` for a plugin named in
`plugins.disabled`, and for `simple_names` until
`plugins.settings.simple_names.enabled` is `true`.

[Loaded plugins](plugins.md#loading-plugins-at-startup) follow the built-in ones, with
the parts they have, their version, grants and the hash of their `plugin.yaml`:

```console
tenant_guard         priority=300  enabled  hooks: tags, names, request; loaded: version="1.0.0" allow=tags,names,request sha256=…
```

## pdbq plugins inspect

```console
$ pdbq plugins inspect /plugins/tenant_guard
```

Prints what the plugin in that directory asks for (tags, kinds of names, claims,
headers, database settings) and the `plugins.load` entry that loads it. It does not
run the plugin and needs no configuration. The entry has the hash of the files as
they are, so check that they come from someone you trust first.
