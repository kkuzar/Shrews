package ui

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kkuzar/Shrews/internal/core"
)

func open(t *testing.T) *core.Index {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n\nfunc Alpha() { Beta() }\nfunc Beta() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	x, err := core.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = x.Close() })
	return x
}

func TestHandler(t *testing.T) {
	h := Handler(open(t))
	for _, c := range []struct {
		host, url, want string
		code            int
	}{
		{"127.0.0.1:80", "/", "<!doctype html>", 200},
		{"localhost:80", "/api/graph?level=symbol", `"p":"syntax"`, 200},
		{"[::1]:80", "/api/search?q=Al", `"name":"Alpha"`, 200},
		{"127.0.0.1", "/api/source?id=2", `"text":"func Beta() {}"`, 200},
		{"127.0.0.1", "/api/source?id=99", `"error"`, 400},
		{"127.0.0.1", "/api/graph?level=file&new=1", `"level":"file"`, 200},
		{"127.0.0.1", "/api/graph?level=x", `"error"`, 400},
		{"127.0.0.1", "/etc/passwd", "", 404},
		{"evil.example:80", "/api/source?id=1", "forbidden", 403},
	} {
		r := httptest.NewRequest("GET", c.url, nil)
		r.Host = c.host
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.code || !strings.Contains(strings.ToLower(w.Body.String()), strings.ToLower(c.want)) {
			t.Errorf("%s%s: %d %.200s", c.host, c.url, w.Code, w.Body)
		}
	}
}

func TestExport(t *testing.T) {
	g := &core.Graph{Root: "</script><script>alert(1)</script>", Nodes: []core.Node{}, Edges: []core.Edge{}}
	p, err := Export(g)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(p, "<script>alert(1)") {
		t.Error("a name can leave the data element")
	}
	_, rest, ok := strings.Cut(p, `<script id="data" type="application/json">`)
	data, _, _ := strings.Cut(rest, "</script>")
	var back core.Graph
	if !ok || json.Unmarshal([]byte(data), &back) != nil || back.Root != g.Root {
		t.Errorf("the page does not hold the data: %.100s", data)
	}
	if _, err := open(t).Update(context.Background(), false); err != nil {
		t.Fatal(err)
	}
}
