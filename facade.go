// Public embedding surface: aliases that let external modules construct a
// Config, implement plugin hooks, and mount pdbq inside their own HTTP mux.
// The implementation stays under internal/; aliases are the contract.
package pdbq

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/suprbdev/pdbcore/confx"
	"github.com/suprbdev/pdbcore/introspect"
	"github.com/suprbdev/pdbcore/pgexec"
	"github.com/suprbdev/pdbcore/plugin/loader"
	"github.com/suprbdev/pdbcore/watch"
	"github.com/suprbdev/pdbq/internal/compile"
	"github.com/suprbdev/pdbq/internal/config"
	"github.com/suprbdev/pdbq/internal/errcode"
	"github.com/suprbdev/pdbq/internal/exec"
	"github.com/suprbdev/pdbq/internal/inflect"
	"github.com/suprbdev/pdbq/internal/live"
	"github.com/suprbdev/pdbq/internal/plugin"
	"github.com/suprbdev/pdbq/internal/schema"
	"github.com/suprbdev/pdbq/internal/server"
	"github.com/suprbdev/pdbq/internal/subscribe"
)

// Configuration. Section types carry a Config suffix to avoid clashing with
// unrelated root-package names.
type (
	Config                 = config.Config
	DatabaseConfig         = config.Database
	ServerConfig           = config.Server
	DocumentCacheConfig    = config.DocumentCache
	LimitsConfig           = config.Limits
	PersistedQueriesConfig = config.PersistedQueries
	SubscriptionsConfig    = config.Subscriptions
	LiveConfig             = config.Live
	IncrementalConfig      = config.Incremental
	AggregatesConfig       = config.Aggregates
	SchemaConfig           = config.Schema
	FiltersConfig          = config.Filters
	AuthConfig             = config.Auth
	JWTConfig              = config.JWT
	HeadersConfig          = config.Headers
	RolesConfig            = config.Roles
	ClaimsConfig           = config.Claims
	RequestSettingsConfig  = config.RequestSettings
	TXConfig               = config.TX
	PartialConfig          = config.Partial
	WatchConfig            = config.Watch
	ErrorsConfig           = config.Errors
	PluginsConfig          = config.Plugins
	PluginSettings         = config.PluginSettings
	LogConfig              = config.Log
	MetricsConfig          = config.Metrics
	ContractConfig         = config.Contract
)

// DefaultConfig returns the documented defaults.
func DefaultConfig() Config { return config.DefaultConfig() }

// LoadConfig builds the effective config: defaults < YAML < PDBQ_* env <
// flags, given as koanf path to value (nil is fine; cliflags.Changed in
// github.com/suprbdev/pdbcore/confx/cliflags reads them from a pflag set).
func LoadConfig(path string, flags map[string]any) (Config, error) {
	return config.Load(path, flags)
}

// Plugin hook surface.
type (
	Plugin         = plugin.Plugin
	CatalogHook    = plugin.CatalogHook
	InflectionHook = plugin.InflectionHook
	SchemaHook     = plugin.SchemaHook
	CompileHook    = plugin.CompileHook
	RequestHook    = plugin.RequestHook
	PluginRegistry = plugin.Registry
)

// LoadedPlugin describes a plugin of plugins.load (see [App.LoadedPlugins]).
type LoadedPlugin = loader.Info

// Types referenced by hook signatures and the executor.
type (
	Catalog        = introspect.Catalog
	InflectKind    = inflect.Kind
	InflectInput   = inflect.Input
	InflectNext    = inflect.Next
	SchemaBuilder  = schema.Builder
	Built          = schema.Built
	CompileFunc    = compile.Func
	CompileRequest = compile.Request
	Statement      = compile.Statement
	Executor       = exec.Executor
	Operation      = exec.Operation
	Result         = exec.Result
	ExecRequest    = exec.Request
)

// Types a [SchemaHook] builds the schema from.
type (
	Table                  = introspect.Table
	Column                 = introspect.Column
	Field                  = schema.Field
	FieldMeta              = schema.FieldMeta
	FieldKind              = schema.FieldKind
	Arg                    = schema.Arg
	Object                 = schema.Object
	Input                  = schema.Input
	InputField             = schema.InputField
	Enum                   = schema.Enum
	EnumValue              = schema.EnumValue
	ConnectionField        = schema.ConnectionField
	ConnectionFieldContext = schema.ConnectionFieldContext
	ConnectionFieldFunc    = schema.ConnectionFieldFunc
	ConnectionSQL          = schema.ConnectionSQL
)

// Types of the routes an embedder serves next to App.Handler (see
// [App.Authenticate], [App.ExecuteAs] and [App.RunAs]).
type (
	Identity  = server.Identity
	AuthError = server.AuthError
	Querier   = pgexec.Querier
)

// ErrorCode is the extensions.code of an error.
type ErrorCode = errcode.Code

// ErrNotExposed is returned by SchemaBuilder.AddConnectionField when the
// schema being built has no connection of the table, or hides a column the
// field reads. A plugin that serves several schemas skips the field then.
var ErrNotExposed = schema.ErrNotExposed

// UserErrorf returns an error whose message reaches the client, with code
// invalid_argument, from a [CompileHook] or a [ConnectionFieldFunc]. Any
// other error of theirs is reported as internal. The message must not name
// tables, columns or SQL types.
func UserErrorf(format string, args ...any) error { return compile.UserErrorf(format, args...) }

// UserErrorCodef is UserErrorf with another code.
func UserErrorCodef(code ErrorCode, format string, args ...any) error {
	return compile.UserErrorCodef(code, format, args...)
}

// QuoteIdent renders name as a quoted SQL identifier.
func QuoteIdent(name string) string { return compile.QuoteIdent(name) }

// WriteAuthError answers a request that [App.Authenticate] refused with err,
// as /graphql does: the status, the WWW-Authenticate challenge and a JSON
// body holding the error. An error other than an [*AuthError] is answered
// with 500 and its message left out.
func WriteAuthError(w http.ResponseWriter, err error) { server.WriteAuthError(w, err) }

// Handler runs the boot pipeline (introspect -> plugins -> schema ->
// executor) and returns the GraphQL http.Handler for embedding in a larger
// mux. Watch mode, when enabled, hot-swaps the schema behind the returned
// handler exactly as Serve does. With metrics on, the handler is
// instrumented and serves metrics.path, unless metrics.addr is set: then the
// embedder mounts App.Metrics().Handler() itself. The caller owns the
// listener; server.addr and request timeouts still apply to the handler's
// internals (the 504 request timeout), but read/idle timeouts are the
// embedder's job. With subscriptions.enabled on, the handler also serves
// WebSocket subscriptions on /graphql; App.Close closes those connections
// and the LISTEN connection. With contracts configured, the handler serves
// each contract's schema under its path instead (see docs/contracts.md).
// Under a path prefix, mount it with http.StripPrefix and set
// server.public_path to the prefix, which the GraphiQL page posts to.
func (a *App) Handler(ctx context.Context) (http.Handler, error) {
	srv, err := a.buildServer(ctx)
	if err != nil {
		return nil, err
	}
	return srv.Handler(), nil
}

// httpServer is what Serve and Handler run: a Server, or a server.Group
// with one Server per contract.
type httpServer interface {
	Handler() http.Handler
	ListenAndServe(ctx context.Context) error
}

// buildServer is the shared boot pipeline behind Serve and Handler.
func (a *App) buildServer(ctx context.Context) (httpServer, error) {
	if a.mintErr != nil {
		return nil, a.mintErr
	}
	authn, err := a.authenticator()
	if err != nil {
		return nil, err
	}
	for _, w := range confx.IdentityWarnings(a.Config.Auth, a.Config.Roles) {
		a.Log.Warn(w)
	}
	cat, err := a.LoadCatalog(ctx)
	if err != nil {
		return nil, err
	}
	if err := a.Connect(ctx); err != nil {
		return nil, err
	}
	a.logPool(ctx)
	if err := a.initMetrics(); err != nil {
		return nil, err
	}
	var catHash string
	if a.Config.Watch.Enabled {
		if catHash, err = cat.Hash(); err != nil {
			return nil, fmt.Errorf("watch: catalog hash: %w", err)
		}
	}
	if len(a.Config.Contracts) > 0 {
		return a.buildContractServer(ctx, cat, catHash, authn)
	}
	built, err := a.BuildSchema(ctx, cat)
	if err != nil {
		return nil, err
	}
	ex := a.Executor(built)
	srv, err := server.New(a.Config, authn, ex, built.SDL, a.Log)
	if err != nil {
		return nil, err
	}
	srv.SetReadiness(a.pool.Ping)
	var tracker *live.Tracker
	if a.Config.Subscriptions.Enabled {
		hub := subscribe.NewHub(subscribe.PoolDialer(a.pool), a.Log)
		srv.SetSubscriptions(hub)
		if tracker, err = a.liveTracker(ctx, hub); err != nil {
			hub.Close()
			return nil, err
		}
		if tracker != nil {
			srv.SetLive(tracker)
		}
		a.watchMu.Lock()
		a.stops = append(a.stops, func() {
			srv.CloseWebSockets()
			if tracker != nil {
				tracker.Close()
			}
			hub.Close()
		})
		a.watchMu.Unlock()
	}
	if a.Config.Metrics.Addr == "" {
		srv.SetMetrics(a.metrics, a.Config.Metrics.Path)
	} else {
		srv.SetMetrics(a.metrics, "")
	}
	if a.Config.Watch.Enabled {
		a.startWatch(ctx, catHash, func(wctx context.Context, cat *introspect.Catalog) {
			// Atomic swap: in-flight requests keep the old executor.
			nb, err := a.BuildSchema(wctx, cat)
			a.metrics.SchemaRebuilt(err)
			if err != nil {
				a.Log.Error("watch: schema rebuild failed", "err", err)
				return
			}
			srv.Swap(a.Executor(nb), nb.SDL)
			a.installLive(wctx, tracker)
		})
	}
	a.serving.Store(&map[string]*server.Server{"": srv})
	return srv, nil
}

// buildContractServer builds one schema, executor and Server per contract
// from cat and mounts them on a server.Group; watch mode rebuilds every
// contract.
func (a *App) buildContractServer(ctx context.Context, cat *introspect.Catalog, catHash string, authn *server.Authenticator) (*server.Group, error) {
	group := server.NewGroup(a.Config, a.Log)
	group.SetReadiness(a.pool.Ping)
	if a.Config.Metrics.Addr == "" {
		group.SetMetrics(a.metrics, a.Config.Metrics.Path)
	}
	servers := make([]*server.Server, len(a.Config.Contracts))
	serving := make(map[string]*server.Server, len(a.Config.Contracts))
	for i, ct := range a.Config.Contracts {
		built, err := a.BuildContractSchema(ctx, cat, ct.Name)
		if err != nil {
			return nil, err
		}
		srv, err := server.New(a.Config, authn, a.executor(built, a.instrumentsFor(ct.Name), ct.Name), built.SDL, a.Log)
		if err != nil {
			return nil, err
		}
		srv.SetMetrics(a.metricsFor(ct.Name), "")
		group.Add(ct.URLPath(""), srv)
		servers[i], serving[ct.Name] = srv, srv
		a.Log.Info("contract ready", "contract", ct.Name, "path", ct.URLPath(""))
	}
	var tracker *live.Tracker
	if a.Config.Subscriptions.Enabled {
		hub := subscribe.NewHub(subscribe.PoolDialer(a.pool), a.Log)
		var err error
		if tracker, err = a.liveTracker(ctx, hub); err != nil {
			hub.Close()
			return nil, err
		}
		for _, srv := range servers {
			srv.SetSubscriptions(hub)
			if tracker != nil {
				srv.SetLive(tracker)
			}
		}
		a.watchMu.Lock()
		a.stops = append(a.stops, func() {
			group.CloseWebSockets()
			if tracker != nil {
				tracker.Close()
			}
			hub.Close()
		})
		a.watchMu.Unlock()
	}
	if a.Config.Watch.Enabled {
		a.startWatch(ctx, catHash, func(wctx context.Context, cat *introspect.Catalog) {
			for i, ct := range a.Config.Contracts {
				nb, err := a.BuildContractSchema(wctx, cat, ct.Name)
				a.metricsFor(ct.Name).SchemaRebuilt(err)
				if err != nil {
					a.Log.Error("watch: schema rebuild failed", "contract", ct.Name, "err", err)
					continue
				}
				servers[i].Swap(a.executor(nb, a.instrumentsFor(ct.Name), ct.Name), nb.SDL)
			}
			a.installLive(wctx, tracker)
		})
	}
	a.serving.Store(&serving)
	return group, nil
}

// liveTracker returns the live query tracker listening through hub, with
// the change triggers installed, or nil when live.enabled is off.
func (a *App) liveTracker(ctx context.Context, hub *subscribe.Hub) (*live.Tracker, error) {
	if !a.Config.Live.Enabled {
		return nil, nil
	}
	m, err := live.NewMetrics(a.metrics)
	if err != nil {
		return nil, err
	}
	t := live.NewTracker(hub, live.Options{
		Channel:     a.Config.Live.Channel,
		Throttle:    a.Config.Live.Throttle,
		Concurrency: a.Config.Live.Concurrency,
		Metrics:     m,
		Log:         a.Log,
	})
	a.installLive(ctx, t)
	return t, nil
}

// installLive installs the change triggers of live queries (or, with
// live.install_triggers off, finds the tables that have them) and
// hands the tracked tables to t. A nil t does nothing.
func (a *App) installLive(ctx context.Context, t *live.Tracker) {
	if t == nil {
		return
	}
	tracked, err := live.Install(ctx, a.pool, live.InstallOptions{
		Channel: a.Config.Live.Channel,
		Schemas: a.Config.Schema.Schemas,
		Create:  a.Config.Live.InstallTriggers,
		Log:     a.Log,
	})
	if err != nil {
		a.Log.Warn("live: cannot install the change triggers; live queries refresh only for tables that already have them", "err", err)
	}
	t.SetTracked(tracked)
}

// startWatch runs the schema watcher until ctx ends or the App closes,
// calling rebuild with every changed catalog.
func (a *App) startWatch(ctx context.Context, catHash string, rebuild func(context.Context, *introspect.Catalog)) {
	wctx, cancel := context.WithCancel(ctx)
	w, err := watch.New(watch.Config{
		Pool:         a.pool,
		Schemas:      a.Config.Schema.Schemas,
		Channel:      a.Config.Watch.Channel,
		TriggerName:  "pdbq_watch",
		InitialHash:  catHash,
		PollInterval: a.Config.Watch.PollInterval,
		Log:          a.Log,
		OnChange:     rebuild,
	})
	if err != nil {
		cancel()
		a.Log.Error("watch: not started", "err", err)
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		go func() {
			select {
			case <-w.Ready():
				a.Log.Info("watch: ready")
			case <-wctx.Done():
			}
		}()
		if err := w.Run(wctx); err != nil {
			a.Log.Error("watch: stopped", "err", err)
		}
	}()
	a.watchMu.Lock()
	a.watchReady = w.Ready()
	a.stops = append(a.stops, func() {
		cancel()
		<-done
	})
	a.watchMu.Unlock()
}

// logPool logs the pool size next to the server's connection limits, and
// warns when the pool is larger than they allow.
func (a *App) logPool(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	l, err := pgexec.ReadConnectionLimits(ctx, a.pool)
	size := int(a.pool.Config().MaxConns)
	if err != nil {
		a.Log.Info("database pool", "max_conns", size, "limits_error", err.Error())
		return
	}
	a.Log.Info("database pool", "max_conns", size, "server_max_connections", l.MaxConnections,
		"reserved_connections", l.Reserved, "role_connection_limit", l.RoleLimit, "connections_in_use", l.InUse)
	for _, w := range pgexec.PoolWarnings(size, l) {
		a.Log.Warn(w)
	}
}
