// Package ui is the relationship view: a page that works from the local server or as one exported file.
package ui

import (
	"context"
	_ "embed" // the page
	"encoding/json"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/kkuzar/Shrews/internal/core"
)

//go:embed index.html
var page string

const slot = `<script id="data" type="application/json">null</script>`

// Export returns the page with the graph inside it.
func Export(g *core.Graph) (string, error) {
	b, err := json.Marshal(g) // Marshal escapes "<", so the data cannot close the script element
	if err != nil {
		return "", err
	}
	return strings.Replace(page, slot, strings.Replace(slot, "null", string(b), 1), 1), nil
}

// Handler serves the page and its data. It answers only requests for a loopback host,
// so that a web site cannot read the code through DNS rebinding.
func Handler(x *core.Index) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(page))
	})
	api := func(path string, f func(ctx context.Context, r *http.Request) (any, error)) {
		mux.HandleFunc("GET /api/"+path, func(w http.ResponseWriter, r *http.Request) {
			var v any
			_, err := x.Update(r.Context(), false) // edits can come while the page is open
			if err == nil {
				v, err = f(r.Context(), r)
			}
			w.Header().Set("Content-Type", "application/json")
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				v = map[string]string{"error": err.Error()}
			}
			_ = json.NewEncoder(w).Encode(v)
		})
	}
	num := func(r *http.Request, k string) int { n, _ := strconv.Atoi(r.FormValue(k)); return n }
	api("graph", func(ctx context.Context, r *http.Request) (any, error) {
		if r.FormValue("new") != "" {
			if err := x.Remap(ctx); err != nil {
				return nil, err
			}
		}
		return x.Graph(ctx, r.FormValue("level"), r.FormValue("focus"), num(r, "depth"), min(num(r, "limit"), 2000))
	})
	api("search", func(ctx context.Context, r *http.Request) (any, error) {
		ns, err := x.Search(ctx, r.FormValue("q"))
		return map[string]any{"nodes": ns}, err
	})
	api("source", func(ctx context.Context, r *http.Request) (any, error) {
		d, text, err := x.Source(ctx, int64(num(r, "id")), r.FormValue("file"), r.FormValue("name"))
		return map[string]any{"path": d.File, "line": d.Doc, "end": d.End, "text": text}, err
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}
