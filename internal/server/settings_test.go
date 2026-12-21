package server

import (
	"context"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/suprbdev/pdbq/internal/config"
	"github.com/suprbdev/pdbq/internal/exec"
)

func TestRequestSettingsFromHeaders(t *testing.T) {
	cfg := config.Config{RequestSettings: config.RequestSettings{Headers: map[string]string{"x-locale": "app.locale", "x-timezone": "timezone"}}}
	h, hook := identityServer(t, jwtAuth(), config.Roles{Switch: true, Anonymous: "anonymous"}, cfg)
	postIdentity(h, http.Header{"X-Locale": {"fr"}, "X-Other": {"ignored"}})
	if want := map[string]string{"app.locale": "fr"}; !reflect.DeepEqual(hook.settings, want) {
		t.Fatalf("settings = %v, want %v", hook.settings, want)
	}
	postIdentity(h, nil)
	if hook.calls != 2 || len(hook.settings) != 0 {
		t.Fatalf("calls = %d, settings without headers = %v", hook.calls, hook.settings)
	}
}

type settingsProbe chan map[string]string

func (p settingsProbe) BeforeOperation(ctx context.Context, op *exec.Operation) (context.Context, error) {
	p <- op.Settings
	return ctx, errCaptured
}

func (settingsProbe) AfterOperation(context.Context, *exec.Operation, *exec.Result) {}

func TestWSRequestSettings(t *testing.T) {
	f := wsServer(t, func(c *config.Config) {
		c.RequestSettings.Headers = map[string]string{"x-locale": "app.locale", "x-timezone": "timezone"}
	})
	probe := make(settingsProbe, 1)
	f.srv.executor.Load().Hooks = []exec.RequestHook{probe}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, f.url, &websocket.DialOptions{
		Subprotocols: []string{subprotocolTransportWS},
		HTTPHeader:   http.Header{"X-Locale": {"fr"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.CloseNow() }()
	c := &wsClient{t: t, c: conn}
	c.init(`{"headers":{"x-timezone":"Asia/Tokyo"}}`)
	c.send(`{"id":"1","type":"subscribe","payload":{"query":"{ __typename }"}}`)
	c.expect("error")
	if got, want := <-probe, map[string]string{"app.locale": "fr"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("settings = %v, want %v (upgrade request headers only)", got, want)
	}
}
