package e2e

import (
	"strings"
	"testing"
	"time"

	"github.com/suprbdev/pdbq/internal/config"
)

// TestNoSQLQueriesSkipThePool: queries answered in memory do not wait for the
// one pooled connection while another request holds it.
func TestNoSQLQueriesSkipThePool(t *testing.T) {
	url := parallelServer(t, 1, func(c *config.Config) {
		c.Database.MaxConns = 1
		headersIdentity(c)
	})
	user := map[string]string{"X-Pdbq-Claim-Role": "app_user"}
	busy := make(chan string, 1)
	go func() { busy <- postRaw(t, url, `{ cellAfter(seconds: 2) }`, nil) }()
	time.Sleep(300 * time.Millisecond)
	for _, q := range []struct{ query, want string }{
		{`{ __typename }`, `{"data":{"__typename":"Query"}}`},
		{`mutation { __typename }`, `{"data":{"__typename":"Mutation"}}`},
		{`{ __schema { queryType { name } } __type(name: "Cell") { name } }`, `{"data":{"__schema":{"queryType":{"name":"Query"}},"__type":{"name":"Cell"}}}`},
	} {
		if got := postRaw(t, url, q.query, user); got != q.want {
			t.Errorf("%s: got %s, want %s", q.query, got, q.want)
		}
	}
	select {
	case got := <-busy:
		t.Errorf("the queries were answered only after the busy connection was free (%s)", got)
	default:
		if got := <-busy; !strings.HasPrefix(got, `{"data":{"cellAfter":`) {
			t.Errorf("slow query: %s", got)
		}
	}
}
