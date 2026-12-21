// Command pdbq-embed is a complete program embedding pdbq from a module of
// its own: two plugins that add connection fields (histogram.go, export.go)
// and a REST route next to the GraphQL endpoint that shares its
// authentication, schema and row-level security.
//
// It serves public.item (id int primary key, size int, updated_at
// timestamptz) with the configuration of the file named by the first
// argument.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/suprbdev/pdbq"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	path := ""
	if len(os.Args) > 1 {
		path = os.Args[1]
	}
	cfg, err := pdbq.LoadConfig(path, nil)
	if err != nil {
		return err
	}
	app := newApp(cfg, "public")
	defer app.Close()
	h, err := newHandler(ctx, app, "public")
	if err != nil {
		return err
	}

	srv := &http.Server{Addr: cfg.Server.Addr, Handler: h, ReadHeaderTimeout: 10 * time.Second}
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-drained
	return nil
}

// newApp returns pdbq with the two plugins on the item table of schema.
func newApp(cfg pdbq.Config, schema string) *pdbq.App {
	return pdbq.New(cfg, pdbq.WithPlugins(
		histogram{table: schema + ".item", column: "size", field: "sizeHistogram"},
		export{table: schema + ".item", columns: []string{"id", "size"}},
	))
}

// newHandler serves GraphQL and, next to it, GET /items.csv.
func newHandler(ctx context.Context, app *pdbq.App, schema string) (http.Handler, error) {
	graphql, err := app.Handler(ctx)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.Handle("/", graphql)
	mux.Handle("GET /items.csv", itemsCSV{app: app, schema: schema})
	return mux, nil
}

// itemsCSV serves the items of at least ?minSize=, largest first, as the
// requesting user sees them.
type itemsCSV struct {
	app    *pdbq.App
	schema string
}

const itemsQuery = `query ($min: Int!) {
  allItems(filter: {size: {greaterThanOrEqualTo: $min}}) { csv(orderBy: [SIZE_DESC], limit: 10000) }
}`

func (h itemsCSV) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id, err := h.app.Authenticate(r)
	if err != nil {
		pdbq.WriteAuthError(w, err)
		return
	}
	minSize := int64(0)
	if v := r.URL.Query().Get("minSize"); v != "" {
		if minSize, err = strconv.ParseInt(v, 10, 32); err != nil {
			http.Error(w, "minSize must be an integer", http.StatusBadRequest)
			return
		}
	}

	etag, err := h.version(r.Context(), id)
	if err != nil {
		log.Printf("items.csv: version: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("Vary", "Authorization")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	res, err := h.app.ExecuteAs(r.Context(), id, pdbq.ExecRequest{
		Query:            itemsQuery,
		Variables:        map[string]any{"min": minSize},
		StatementTimeout: 5 * time.Second,
	})
	if err != nil {
		log.Printf("items.csv: %v", err)
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	if len(res.Errors) > 0 {
		log.Printf("items.csv: %v", res.Errors)
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	var items struct{ CSV string }
	raw, _ := res.Get("allItems")
	if err := json.Unmarshal(raw, &items); err != nil {
		log.Printf("items.csv: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	_, _ = w.Write([]byte(items.CSV))
}

// version is an entity tag of the items that id may read.
func (h itemsCSV) version(ctx context.Context, id pdbq.Identity) (string, error) {
	var tag string
	err := h.app.RunAs(ctx, id, func(q pdbq.Querier) error {
		return q.QueryRow(ctx, `SELECT md5(concat_ws('|', count(*), max(updated_at))) FROM `+
			pdbq.QuoteIdent(h.schema)+`.item`).Scan(&tag)
	})
	return `"` + tag + `"`, err
}
