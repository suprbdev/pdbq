package server

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/suprbdev/pdbq/internal/config"
)

var fetcherURL = regexp.MustCompile(`createFetcher\(\{url: '([^']*)'\}\)`)

// TestGraphiQLPublicPath mounts the handler under a stripped prefix and
// checks that the page posts to a URL that reaches its GraphQL endpoint.
func TestGraphiQLPublicPath(t *testing.T) {
	cfg := config.Config{Server: config.Server{Introspection: true, GraphiQL: true, ReadyzTimeout: 1, PublicPath: "/api/v2"}}
	group := NewGroup(cfg, nil)
	group.Add("/", groupServer(t, cfg, "type Query { internal: Boolean }"))
	group.Add("/public", groupServer(t, cfg, "type Query { public: Boolean }"))
	for name, tc := range map[string]struct {
		h          http.Handler
		page, want string
	}{
		"server":        {groupServer(t, cfg, "type Query { ok: Boolean }").Handler(), "/api/v2/", "/api/v2/graphql"},
		"root contract": {group.Handler(), "/api/v2/", "/api/v2/graphql"},
		"contract":      {group.Handler(), "/api/v2/public/", "/api/v2/public/graphql"},
	} {
		t.Run(name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.Handle("/api/v2/", http.StripPrefix("/api/v2", tc.h))
			rec := get(t, mux, tc.page)
			m := fetcherURL.FindStringSubmatch(rec.Body.String())
			if rec.Code != http.StatusOK || m == nil || m[1] != tc.want {
				t.Fatalf("GET %s = %d, fetcher URL %q, want %q", tc.page, rec.Code, m, tc.want)
			}
			req := httptest.NewRequest("POST", m[1], strings.NewReader("{}"))
			rec = httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnsupportedMediaType {
				t.Errorf("POST %s without a content type = %d, want 415 from the GraphQL endpoint", m[1], rec.Code)
			}
		})
	}
}
