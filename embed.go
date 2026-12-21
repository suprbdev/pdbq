package pdbq

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"

	"github.com/suprbdev/pdbcore/pgexec"
	"github.com/suprbdev/pdbq/internal/exec"
	"github.com/suprbdev/pdbq/internal/server"
)

// ErrNotServing is returned by [App.ExecuteAs] and [App.RunAs] before
// Handler or Serve has built the schema, and after Close.
var ErrNotServing = errors.New("pdbq: the app is not serving")

// ErrNoRole is returned by [App.ExecuteAs] and [App.RunAs] for an
// [Identity] without a role that [App.Authenticate] did not return: it
// would run as the connection role, which usually bypasses row-level
// security.
var ErrNoRole = errors.New("pdbq: the identity has no role")

// authenticator returns the App's request authenticator, built on first
// use.
func (a *App) authenticator() (*server.Authenticator, error) {
	a.authnOnce.Do(func() {
		a.authn, a.authnErr = server.NewAuthenticator(a.Config.Auth, a.Config.Roles, a.Log)
	})
	return a.authn, a.authnErr
}

// Authenticate verifies the credentials of r as /graphql does and returns
// the identity it would run as: the claims, the role and the settings of
// request_settings.headers. Refused credentials are an [*AuthError], which
// [WriteAuthError] answers with. It needs no prior Handler or Serve call.
func (a *App) Authenticate(r *http.Request) (Identity, error) {
	authn, err := a.authenticator()
	if err != nil {
		return Identity{}, err
	}
	return server.Authenticate(authn, a.Config.RequestSettings, r)
}

// ExecuteAs runs a GraphQL request as id on the schema that the last
// Handler or Serve call is serving, following watch-mode rebuilds, with the
// document cache, plugin hooks, limits and metrics of /graphql. ctx bounds
// the request; server.request_timeout and persisted_queries do not apply.
//
// id is usually the result of [App.Authenticate]. For one the caller fills
// in, such as the role of a webhook, roles.allowed is not checked. req must
// leave Claims and Role empty; its Settings are added to the ones of id,
// and its StatementTimeout can lower the configured one. With contracts
// configured, req.Contract names the one to run on.
//
// The error reports a request that could not start ([ErrNotServing],
// [ErrNoRole], a wrong contract); errors of the GraphQL request itself are
// in the result, as in a response of /graphql.
func (a *App) ExecuteAs(ctx context.Context, id Identity, req ExecRequest) (*Result, error) {
	servers := a.serving.Load()
	if servers == nil {
		return nil, ErrNotServing
	}
	if req.Role != "" || req.Claims != nil {
		return nil, errors.New("pdbq: ExecuteAs takes the role and claims from the identity, not from the request")
	}
	if err := a.checkIdentity(id); err != nil {
		return nil, err
	}
	srv := (*servers)[req.Contract]
	if srv == nil {
		if req.Contract == "" {
			return nil, errors.New("pdbq: contracts are configured: name one in ExecRequest.Contract")
		}
		_, err := a.Config.Contract(req.Contract)
		return nil, err
	}
	req.Claims, req.Role = id.Claims, id.Role
	req.Settings = mergeSettings(id.Settings, req.Settings)
	return srv.Executor().Execute(ctx, req), nil
}

// RunAs calls fn in a transaction that runs as id: its role, its claims and
// its settings, with request_settings.static, are applied as for a GraphQL
// request, which [App.Pool] does not do. The transaction commits unless fn
// returns an error, which RunAs returns unchanged. It has the isolation of
// transactions.isolation and runs again, up to transactions.max_retries
// times, after a serialization failure or deadlock, so fn may be called more
// than once. Read-only mode does not apply to it.
func (a *App) RunAs(ctx context.Context, id Identity, fn func(q Querier) error) error {
	if a.serving.Load() == nil {
		return ErrNotServing
	}
	if err := a.checkIdentity(id); err != nil {
		return err
	}
	iso, err := pgexec.ParseIsolation(a.Config.TX.Isolation)
	if err != nil {
		return fmt.Errorf("transactions.isolation: %w", err)
	}
	return pgexec.RunTx(ctx, a.pool, pgexec.TxOptions{
		Isolation:  iso,
		MaxRetries: a.Config.TX.MaxRetries,
		RLS:        true,
		Log:        a.Log,
	}, pgexec.Identity{
		Role:              id.Role,
		Claims:            id.Claims,
		ClaimsPrefix:      a.Config.Claims.Prefix,
		ClaimsJSONSetting: a.Config.Claims.JSONSetting,
		Settings:          mergeSettings(a.Config.RequestSettings.Static, id.Settings),
	}, fn)
}

// checkIdentity refuses an identity that would run as the connection role
// without the configuration asking for it.
func (a *App) checkIdentity(id Identity) error {
	if id.Role == "" && !id.Authenticated() && a.Config.Roles.Switch {
		return ErrNoRole
	}
	return nil
}

func mergeSettings(base, over map[string]string) map[string]string {
	out := make(map[string]string, len(base)+len(over))
	maps.Copy(out, base)
	maps.Copy(out, over)
	return out
}

// OperationFromContext returns the operation being executed, for a
// [CompileHook] or a function called below a [RequestHook]; nil outside a
// request.
func OperationFromContext(ctx context.Context) *Operation { return exec.OperationFromContext(ctx) }

// ClaimsFromContext returns the verified claims of the operation being
// executed, nil outside a request.
func ClaimsFromContext(ctx context.Context) map[string]any { return exec.ClaimsFromContext(ctx) }
