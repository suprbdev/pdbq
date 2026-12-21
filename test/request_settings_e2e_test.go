package e2e

import (
	"strings"
	"testing"

	"github.com/suprbdev/pdbq/internal/config"
)

// TestRequestSettings: allowlisted headers and static values are settings
// for that request only, next to a JWT identity, on a one-connection pool.
func TestRequestSettings(t *testing.T) {
	const secret = "request-settings-secret"
	url := idtServer(t, func(c *config.Config) {
		c.Database.MaxConns = 1
		c.Errors.Detail = "prod"
		jwtIdentity(c, secret)
		c.RequestSettings.Headers = map[string]string{"x-locale": "app.locale", "x-timezone": "timezone"}
		c.RequestSettings.Static = map[string]string{"app.media_url": "https://media.example.com"}
	})
	all := map[string]string{"X-Locale": "fr'; --", "X-Timezone": "Asia/Tokyo", "X-Other": "x"}
	base := postRaw(t, url, `{ idtSettings }`, nil)
	if !strings.Contains(base, `"anonymous||`) || !strings.HasSuffix(base, `|https://media.example.com"}}`) || strings.Contains(base, "Tokyo") {
		t.Fatalf("without headers: %s", base)
	}
	if got, want := postRaw(t, url, `{ idtSettings }`, all), `{"data":{"idtSettings":"anonymous|fr'; --|Asia/Tokyo|https://media.example.com"}}`; got != want {
		t.Fatalf("query:\ngot  %s\nwant %s", got, want)
	}
	if got := postRaw(t, url, `mutation { idtSetMutation(input: {}) { string } }`, all); !strings.Contains(got, `fr'; --|Asia/Tokyo`) {
		t.Fatalf("mutation: %s", got)
	}
	if got := postRaw(t, url, `{ idtSettings }`, nil); got != base {
		t.Fatalf("settings leaked into the next request:\ngot  %s\nwant %s", got, base)
	}
	if got := postRaw(t, url, `{ idtSettings }`, map[string]string{"X-Timezone": "Not/AZone"}); !strings.Contains(got, `"code":"pg:22023"`) {
		t.Fatalf("invalid time zone: %s", got)
	}
	if got := postRaw(t, url, `{ idtSettings }`, nil); got != base {
		t.Fatalf("after a failed request: %s", got)
	}
}
