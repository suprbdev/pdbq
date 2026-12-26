package pdbq

import (
	"context"
	"errors"
	"slices"

	"github.com/suprbdev/pdbcore/confx"
	"github.com/suprbdev/pdbcore/plugin/loader"

	"github.com/suprbdev/pdbq/internal/config"
	"github.com/suprbdev/pdbq/internal/errcode"
	"github.com/suprbdev/pdbq/internal/exec"
	"github.com/suprbdev/pdbq/internal/inflect"
	"github.com/suprbdev/pdbq/internal/plugins/smartcomments"
)

// readPlugins reads and checks the plugins of plugins.load, and with them
// the names in plugins.disabled. No plugin code runs.
func readPlugins(cfg config.Config) (*loader.Plugins, error) {
	loading := cfg.Plugins.PluginLoading
	if len(loading.Load) == 0 {
		return &loader.Plugins{}, nil
	}
	if err := confx.InvalidConfig(confx.ValidatePluginLoading(loading)); err != nil {
		return nil, err
	}
	p, err := loader.Read(loading, cfg.Plugins.Disabled, loader.Product{
		Name:          "pdbq",
		Kinds:         inflect.Kinds,
		Builtins:      config.BuiltinPluginNames,
		SmartComments: !cfg.DisabledPlugins()[smartcomments.Name],
		Claims:        cfg.Claims,
	})
	if err != nil {
		return nil, err
	}
	known := slices.Concat(config.BuiltinPluginNames, p.Names())
	return p, confx.InvalidConfig(confx.ValidatePluginNames(cfg.Plugins.Disabled, known))
}

// LoadedPlugins describes the plugins of plugins.load, or says what is wrong
// with them. It runs no plugin code.
func (a *App) LoadedPlugins() ([]LoadedPlugin, error) {
	if a.pluginsErr != nil {
		return nil, a.pluginsErr
	}
	return a.plugins.List(), nil
}

// runningPlugins returns the loaded plugins, started on first use.
func (a *App) runningPlugins(ctx context.Context) (*loader.Set, error) {
	if s := a.pluginSet.Load(); s != nil {
		return s, nil
	}
	a.pluginMu.Lock()
	defer a.pluginMu.Unlock()
	if s := a.pluginSet.Load(); s != nil {
		return s, nil
	}
	if a.pluginsErr != nil {
		return nil, a.pluginsErr
	}
	s, err := a.plugins.Start(ctx, a.Log, a.observePlugin)
	if err != nil {
		return nil, err
	}
	a.pluginSet.Store(s)
	return s, nil
}

// closePlugins stops the loaded plugins.
func (a *App) closePlugins() {
	if s := a.pluginSet.Swap(nil); s != nil {
		if err := s.Close(context.Background()); err != nil {
			a.Log.Error("closing the plugins failed", "err", err)
		}
	}
}

// loadedRequests is the request hook of the loaded plugins for one contract
// ("" for the full schema). It runs after the registered request hooks, so
// the plugins see the role and claims the operation runs with.
type loadedRequests struct {
	app      *App
	contract string
}

func (h loadedRequests) BeforeOperation(ctx context.Context, op *exec.Operation) (context.Context, error) {
	plugins, err := h.app.runningPlugins(ctx)
	if err != nil {
		return ctx, h.failed(err)
	}
	if !plugins.HandlesRequests() {
		return ctx, nil
	}
	q := &loader.Request{
		Operation: op.Name,
		Type:      string(op.Type),
		Contract:  h.contract,
		Role:      op.Role,
		Claims:    op.Claims,
		Headers:   op.Headers,
	}
	for _, f := range exec.CollectRootFields(op.Definition.SelectionSet, op.Document.Fragments, op.Vars) {
		q.Targets = append(q.Targets, f.Name)
	}
	effects, err := plugins.BeforeRequest(ctx, q)
	var refused *loader.Rejection
	if errors.As(err, &refused) {
		gerr := errcode.Errorf(errcode.OperationRejected, "%s", refused.Message)
		if refused.Reason != "" {
			gerr.Extensions["reason"] = refused.Reason
		}
		return ctx, gerr
	}
	if err != nil {
		return ctx, h.failed(err)
	}
	for name, value := range effects.Settings {
		op.Settings[name] = value
	}
	op.ForceTx = op.ForceTx || effects.ForceTx
	return ctx, nil
}

func (loadedRequests) AfterOperation(context.Context, *exec.Operation, *exec.Result) {}

// failed logs err and returns the error the client gets instead: the text of
// any other error of a request hook reaches the client.
func (h loadedRequests) failed(err error) error {
	h.app.Log.Error("request hook of a loaded plugin failed", "err", err)
	return errcode.Errorf(errcode.Internal, "internal error")
}
