# Deployment

## Docker image

The root `Dockerfile` is a multi-stage build (`golang:1.27-alpine` →
`gcr.io/distroless/static-debian12:nonroot`) producing a static binary,
entrypoint `pdbq`, default command `serve`. On `amd64`, both the image and
release archives are compiled with `GOAMD64=v3` (x86-64-v3: Intel Haswell /
AMD Excavator or newer); pass `--build-arg GOAMD64=v1` when building for older
x86-64 hardware:

```console
$ make docker-build
$ docker run -e PDBQ_DATABASE_URL=postgres://... \
    -e PDBQ_AUTH_JWT_SECRET_FILE=/run/secrets/jwt_secret \
    -v ./jwt_secret:/run/secrets/jwt_secret:ro -p 8080:8080 pdbq:dev
```

The default `auth.mode: jwt` needs `auth.jwt.secret`, `auth.jwt.secret_file`
or `auth.jwt.jwks_url`; pdbq refuses to start without one (see
[Row-level security](rls.md)).

Distroless has no shell, so run health checks from the orchestrator against
`GET /healthz` (liveness) and `GET /readyz` (readiness). `/readyz` pings the
database pool, bounded by `server.readyz_timeout` (default `2s`), and answers
`503` with a GraphQL-style error body (`code: unavailable`) when the ping fails
or times out; `/healthz` only reports that the process is serving.

`{ __typename }` on `/graphql` works as a liveness check too: a query with only
`__typename`, `__schema` and `__type` at its root is answered in memory. It takes
no pool connection, so a busy pool does not delay it, and it says nothing about
the database or the caller's role. Use `/readyz` for that.

## Endpoints

| Path | Purpose |
|---|---|
| `POST /graphql` | the API; the body must be `Content-Type: application/json` (`415` otherwise). `GET` with `?query=` runs queries only (`405` for mutations and subscriptions); see [CSRF](#csrf) |
| `GET /` | GraphiQL (opt-in via `server.graphiql: true`; off by default) |
| `GET /healthz`, `/readyz` | liveness / readiness (`/readyz` pings the database; `503` when unreachable) |
| `GET /schema.graphql` | generated SDL (served with `server.introspection`, on by default) |
| `GET /metrics` | Prometheus metrics (opt-in via `metrics.enabled: true`; path `metrics.path`, or on its own listener with `metrics.addr`); see [metrics.md](metrics.md) |

### Behind a path prefix

pdbq serves the paths above from the root. To reach it under a prefix, strip the
prefix in the reverse proxy (or with `http.StripPrefix` when
[embedding](plugins.md#embedding-custom-routes-next-to-graphql)) and tell pdbq
about it, so that the GraphiQL page posts to the right URL:

```yaml
server:
  graphiql: true
  public_path: /api/v2   # the page posts to /api/v2/graphql
```

Open the page with a trailing slash (`/api/v2/`). With
[contracts](contracts.md), a contract's path comes after the prefix:
`/api/v2/public/graphql`. `server.public_path` changes no route and is not
needed when GraphiQL is off.

### Logged queries

GET requests carry the query and variables in the URL, so proxy, load
balancer, and server access logs along the path will record them. If your
queries or variables are sensitive, use POST only and consider stripping or
truncating the query string in intermediary log formats.

## Production checklist

- PostgreSQL 14 or later: older servers are refused at introspection and on
  every pool connection.
- **Terminate TLS in front of pdbq.** The server speaks plain HTTP only —
  JWTs, claims and all query data cross the wire in cleartext until a
  TLS-terminating reverse proxy, load balancer or ingress controller sits in
  front. Never expose the pdbq port directly to untrusted networks.
- `roles.switch: true` (the default) with a **non-superuser** connection
  role that has been granted the request roles (`GRANT anonymous, app_user
  TO pdbq_conn`), and `roles.allowed` listing the roles tokens may select.
  The starter from `pdbq config init` turns role switching and
  authentication off: configure both before production.
- `auth.mode: jwt` with a strong secret, preferably from a file
  (`auth.jwt.secret_file: /run/secrets/jwt_secret`), or a JWKS URL (or
  `headers` strictly behind a gateway that strips every client-supplied
  header starting with `auth.headers.prefix` (`X-Pdbq-Claim-` by default) in
  any letter case, with `auth.headers.trusted_proxies` set to the gateway's
  addresses and `auth.headers.claims` to the claims it injects).
- Decide on anonymous access: `roles.anonymous` is empty by default, so
  requests without credentials get `401`. Set it to the role public
  requests should use.
- `errors.detail: prod` (default) — constraint violations pass through,
  internals do not; a violation naming a table, column or foreign key the
  schema does not expose (omitted, hidden by the contract, or outside
  `schema.schemas`) gets a generic message such as `foreign key violation`
  (see [Contracts](contracts.md#security)). Use `strict` if constraint/column names in error
  messages are themselves sensitive (hides all database error messages).
- Set `server.introspection: false` in production unless you want the
  schema public: introspection and the SDL at `/schema.graphql` (both on by
  default, like pdbr's OpenAPI document) hand an attacker a map of every
  table, column and relation. Turning it off closes both channels (and
  breaks GraphiQL and schema-aware clients; leave `server.graphiql` off,
  its default). It also leaves the
  "Did you mean …" suggestions out of validation errors, which would
  otherwise let a client rebuild the schema by guessing names. The base
  messages still name the parent type of an unknown field (`Cannot query
  field "x" on type "User"`) and the expected type of a mistyped value, as
  in graphql-js and Apollo Server.
- Boot from a schema cache (see [caching.md](caching.md)) so the runtime
  role needs no catalog privileges; leave `watch.enabled` off.
- Set `limits.max_depth` / `limits.max_cost` to fit your workload;
  `database.statement_timeout` (default 25s, below the 30s
  `server.request_timeout`) backstops runaway queries.
- Resource limits: `database.max_conns` bounds the pool; each request uses
  one connection, more with `transactions.parallel_fields`. See
  [Performance tuning](#performance-tuning) for its size.
- If you enable `metrics.enabled`, set `metrics.addr` (e.g. `:9090`) to a
  port only your Prometheus can reach: the endpoint is unauthenticated, and
  its route and error counts describe your traffic.

## CSRF

`/graphql` only accepts requests that a cross-site page cannot send
without a CORS preflight, following the
[GraphQL-over-HTTP](https://graphql.github.io/graphql-over-http/draft/)
spec:

- `POST` requires `Content-Type: application/json` (parameters such as
  `charset=utf-8` are fine). Any other type, including a missing header and
  the CORS-safelisted `text/plain`, `application/x-www-form-urlencoded` and
  `multipart/form-data`, answers `415 Unsupported Media Type` without
  reading the body.
- `GET` runs query operations only. A mutation or subscription, including
  one sent as a persisted query hash, answers `405 Method Not Allowed` with
  `Allow: POST`.

A browser preflights a cross-origin `application/json` POST, and pdbq
answers preflights only for `server.cors_origins`, so a page on another
origin cannot make a victim's browser run a mutation with its cookies. This
matters when identity comes from ambient credentials: `auth.mode:
headers` behind a gateway that authenticates with a session cookie, client
certificates, or IP allowlists. Bearer JWTs are not sent automatically by
the browser and were never exposed. GraphiQL and the usual GraphQL clients
(Apollo Client, urql, graphql-request, Relay) already send
`application/json`. WebSocket upgrades are covered separately: their
`Origin` must be the server's own host or match `server.cors_origins`.

## Persisted queries / APQ

- `persisted_queries.apq: true` enables Apollo automatic persisted queries: clients send
  `extensions.persistedQuery = {version: 1, sha256Hash}` instead of the query
  text; a miss returns the standard `PersistedQueryNotFound` response (code
  `persisted_query_not_found`) and the
  client retries once with the full document, registering it in an in-memory
  cache (bounded, FIFO eviction; empty after every restart until clients
  re-register).
- `persisted_queries.path` preloads a JSON file of
  `{"<sha256 hex>": "<GraphQL document>"}` entries (validated at startup,
  never evicted).
- `persisted_queries.only: true` locks the endpoint down to persisted queries:
  requests without a `persistedQuery` extension are rejected (`400`,
  `persisted_query_required`). Combine with a file (and `apq: false`) for a
  strict build-time allowlist — client registration is refused without `apq`
  (`400`, `persisted_query_not_supported`).
- With persisted queries off, a hash-only request gets the standard
  `PersistedQueryNotSupported` response (code
  `persisted_query_not_supported`), so Apollo clients stop sending hashes
  and send the full query.

## Rate limiting

pdbq has **no built-in rate limiter** for HTTP requests. The per-request
protections (`limits.max_body_bytes`, `limits.max_query_tokens`,
`limits.max_input_depth`, `limits.max_selections`, `limits.max_introspection_bytes`,
`limits.max_field_comparisons`, `server.request_timeout`,
`limits.max_depth`, `limits.max_cost`, `limits.max_page_size`,
`database.statement_timeout`) bound the cost of a single request, but
nothing stops a client from sending many maximally-expensive requests in
parallel. WebSocket subscriptions are bounded per connection
(`subscriptions.max_per_connection`,
`subscriptions.subscribe_rate`) and per server
(`subscriptions.max_connections`,
`subscriptions.max_operations`), but not per client.

Run a rate limiter in front of pdbq in production:

- **nginx**: `limit_req_zone $binary_remote_addr zone=graphql:10m rate=10r/s;`
  plus `limit_req zone=graphql burst=20;` on the `/graphql` location.
- **Envoy**: `envoy.filters.http.local_ratelimit` (per-instance token bucket)
  or the global rate limit service for cluster-wide budgets.
- **Cloud load balancers / API gateways**: most support per-client request
  budgets out of the box.

Key by client IP at minimum; if you terminate JWTs at a gateway, keying by
the authenticated subject gives fairer budgets than IP alone.


## Performance tuning

`pdbq tune` suggests values for the settings below from the container, the
configuration and the database, for a goal ([cli.md](cli.md#pdbq-tune)).

- **Connection pool (`database.max_conns`).** The pool, not the CPU of
  pdbq, limits most deployments: each running request holds a connection, and
  the default of 10 keeps at most 10 database cores busy per instance. Size it
  from the database:
  - Count connections across all replicas: the pool size times the number of
    pdbq instances. Aim for one to two per database core (vCPU). Beyond that,
    queries mostly wait for each other inside the database.
  - Stay below `max_connections` less its reserved connections and what other
    clients use. pdbq logs the pool size and those limits at startup, and warns
    when the pool is larger than the server or the login role allows.
  - Check under real traffic. `pdbq_db_pool_empty_acquire_wait_seconds_total`
    rising while the database has idle CPU means the pool is too small. A busy
    database means it is large enough: a larger pool then adds only
    contention.
  - CPU for pdbq itself helps up to about 4 CPUs with light queries (rows by
    key, short lists). Queries that keep the database busy do not get faster
    with more.
  - [`transactions.parallel_fields`](#parallel-root-fields) lets one request
    hold up to that many connections, and `incremental.max_responses` keeps
    connections for deferred payloads; count both in.
- **`GOMAXPROCS` and container CPU limits.** In containers with a cgroup CPU
  quota (Kubernetes `limits.cpu`, Docker `--cpus`), Go 1.25+ sets `GOMAXPROCS`
  to the quota rounded up, but never below 2. At one CPU or less, `pdbq serve`
  therefore sets it to 1 itself and logs so: two busy threads would use up the
  quota early in each 100 ms period, and the kernel would stop the process for
  the rest. The value then stays until a restart, even if the quota is raised.
  Setting the `GOMAXPROCS` environment variable overrides both. A program
  embedding pdbq chooses its own (`maxprocs.FitQuota` of `pdbcore` does the
  same).
- **p99 far above the p50.** Check `nr_throttled` in the container's
  `/sys/fs/cgroup/cpu.stat` first (`container_cpu_cfs_throttled_periods_total`
  in Kubernetes metrics). If it grows under load, the process is waiting for
  its CPU quota, not for the database: raise the limit or add replicas.
- **Garbage collection and container memory limits.** With Go's default
  `GOGC=100` and a small live heap, garbage collection takes a large share of a
  small CPU limit, above all with large responses. Go does not read the
  container's memory limit either. When the container has one of 128 MiB or more
  (Kubernetes `limits.memory`, Docker `--memory`), `pdbq serve` therefore sets
  `GOMEMLIMIT` to that limit less a reserve, the larger of 20% and 64 MiB, and
  `GOGC` to 400, and logs so. The process then uses more memory than before, up
  to about the container's limit under heavy load; close to it, the collector
  runs more often instead. Without a memory limit nothing changes.
  - The `GOGC` and `GOMEMLIMIT` environment variables win, each for itself.
    `GOGC=100` gives back the default pace, for example when
    `requests.memory` is far below `limits.memory` and the node is short of
    memory. `GOMEMLIMIT=off` keeps both defaults.
  - Without a container limit, set both yourself: `GOMEMLIMIT=800MiB GOGC=400`.
    Do not raise `GOGC` alone, as nothing then bounds the heap.
  - A program embedding pdbq chooses its own (`memlimit.FitLimit` of `pdbcore`
    does the same).
- **Hosts without a CPU limit.** On high-core bare-metal hosts or containers
  without a CPU limit, running with an unconstrained `GOMAXPROCS` (for example
  32+ threads for a database-bound API) wastes CPU on Go scheduler spinning and
  can reduce throughput; set `GOMAXPROCS` to match the concurrency budget you
  want the process to occupy (typically 2–8 per instance, scaling horizontally).
- **CPU architecture (`GOAMD64`).** Prebuilt `amd64` release binaries and
  container images target `GOAMD64=v3` (AVX2, BMI1/2, FMA, LZCNT — 2013+
  x86-64 CPUs). Override with `make build GOAMD64=v1` or
  `docker build --build-arg GOAMD64=v1` when targeting older x86-64 hardware.
- **Profile-Guided Optimization (PGO).** If your deployment is CPU-bound on
  GraphQL compilation, introspection or response compression, you can rebuild
  `pdbq` with a CPU profile captured from your own steady-state traffic:
  1. Embed `pdbq.New(cfg).Serve(ctx)` with `net/http/pprof` bound to a private
     loopback port (the stock binary intentionally omits `/debug/pprof`).
  2. Warm up the instance under representative traffic and realistic
     `GOMAXPROCS`, then capture a steady-state profile (`curl -o default.pgo
     'http://127.0.0.1:<pprof-port>/debug/pprof/profile?seconds=30'`). Avoid
     capturing startup introspection or cold-cache noise.
  3. Rebuild with `-pgo=default.pgo` (or place `default.pgo` in `cmd/pdbq/` so
     `go build` picks it up automatically):
     ```console
     $ CGO_ENABLED=0 GOAMD64=v3 go build -trimpath -pgo=default.pgo \
         -ldflags="-s -w" -o bin/pdbq ./cmd/pdbq
     ```
  Do **not** combine `-pgo` with `-gcflags=all=-l=4`: stacking aggressive global
  inlining on top of PGO's hot-path budget causes over-inlining and regresses
  throughput. Always benchmark the PGO binary against a baseline build on your
  target workload.

## Parallel root fields

The root fields of a query run one after another on one connection, so the
latency of an operation is the sum of its root fields. With

```yaml
transactions:
  parallel_fields: 4
```

up to four of them run at the same time, each on its own pool connection. It
shortens operations with several slow root fields (a page loading independent
lists, a dashboard of aggregates) on a server with CPU and connections to
spare. The total work stays the same, so it does not help a saturated server,
and operations with only fast fields gain little (at `repeatable_read` they get
slower).

- **Connections.** An operation takes extra connections only while the pool
  has free ones, and never waits for one while it holds another. Otherwise its
  fields run in one batch as without the setting. One request can hold up to
  `parallel_fields` connections, so size `database.max_conns` for it.
- **Consistency.** At `transactions.isolation: read_committed` every
  statement sees its own snapshot, in parallel or not. At `repeatable_read`,
  also when it is the server's `default_transaction_isolation` (read once per
  schema build), the fields share one snapshot through
  `pg_export_snapshot()`, which costs some extra round trips. At
  `serializable` the fields stay in sequence. With the setting on, the
  configured isolation level also applies to queries of several root fields
  without a role or claims, which otherwise run outside a transaction.
- **Identity.** The role, the claims and the request settings are applied on
  every connection.
- **Scope.** Queries only. Mutations, `transactions.per_request`, operations
  for which a plugin sets `ForceTx`, subscription events, live queries and
  incremental delivery keep their fields in sequence.

## Releasing

Releases are tags. `make release` (interactive) refuses a dirty tree, prompts
for `vX.Y.Z`, runs the tests and lint, creates an annotated tag and pushes it.
The `Release` workflow (`.github/workflows/release.yaml`) then, on the `v*` tag:

1. runs `go test -race ./...`;
2. cross-compiles `linux/amd64`, `linux/arm64`, `darwin/amd64`, `darwin/arm64`
   and `windows/amd64` archives (`pdbq_X.Y.Z_<os>_<arch>.tar.gz` / `.zip`)
   with `-X main.version=vX.Y.Z`;
3. generates a CycloneDX SBOM (`pdbq_X.Y.Z_sbom.cdx.json`) and writes
   `checksums.txt` (sha256) over the archives and the SBOM;
4. signs `checksums.txt` with cosign (keyless, `checksums.txt.sigstore.json`) and
   attests build provenance for the files it lists;
5. creates the GitHub release with generated notes and the files attached;
6. builds the multi-arch image (`linux/amd64`, `linux/arm64`) with buildkit SBOM
   and provenance attestations, pushes it to `ghcr.io/suprbdev/pdbq` and
   `docker.io/suprbdev/pdbq` (tags `X.Y.Z`, `vX.Y.Z`, `X.Y`, and `X` from 1.0)
   and signs it with cosign (Docker Hub needs the `DOCKERHUB_USERNAME` /
   `DOCKERHUB_TOKEN` repository secrets).

Publishing, signing and attestation steps are skipped under
[act](https://github.com/nektos/act) (`if: ${{ !env.ACT }}`), so
`act -n -W .github/workflows/release.yaml` dry-runs the workflow locally.
`go install github.com/suprbdev/pdbq/cmd/pdbq@vX.Y.Z` builds report the module
version in `--version` too. Verification commands are in
[SECURITY.md](../SECURITY.md#verifying-releases).

Release order across the three repositories is pdbcore, then pdbq, then pdbr. To
pick up a new pdbcore release, run `go get github.com/suprbdev/pdbcore@vX.Y.Z`
and `go mod tidy`, regenerate goldens and `db/init/01-schema.sql` (`make
fixture`) if the fixture changed, run `make test test-e2e lint`, move the
"Unreleased" notes in `CHANGELOG.md` under the new version, then `make release`.
Verify the release lists 5 archives, the SBOM, `checksums.txt` and its bundle,
and that `docker run ghcr.io/suprbdev/pdbq:X.Y.Z --version` prints the tag.
