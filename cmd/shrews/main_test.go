package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kkuzar/Shrews/internal/core"
)

func repo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n\nfunc Alpha() { Beta() }\nfunc Beta() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestCommands(t *testing.T) {
	dir := repo(t)
	page := filepath.Join(t.TempDir(), "g.html")
	for _, c := range []struct{ args, want string }{
		{"help", "shrews"}, {"", "Usage"}, {"version", "shrews "}, {"agents", "shrews refs NAME"},
		{"show Alpha", "func Alpha() { Beta() }"}, {"index", "1 files: 0 updated"}, {"refs Beta", "in Alpha"}, {"status", "go 1"},
		{"index b", "(the index is partial: only b)"}, {"index", "0 files"}, {"s Alpha", "partial: only b"}, {"index -all", "1 files: 1 updated"}, {"index a.go -exclude x", "1 files"}, {"index -all", "1 files"},
		{"graph -json", `"level":"dir"`}, {"graph Beta -json", `"level":"symbol"`}, {"graph -html " + page, "nodes"},
		{"status -skipped", "0 files are larger than max-size (2 MB)"}, {"report", "refs"}, {"report -bench", "calls that fit several definitions"}, {"report -delete", ""}, {"report", "Nothing was sent"},
	} {
		var out bytes.Buffer
		if err := run(context.Background(), append([]string{"-C", dir}, strings.Fields(c.args)...), nil, &out, io.Discard); err != nil {
			t.Errorf("%s: %v", c.args, err)
		}
		if !strings.Contains(out.String(), c.want) {
			t.Errorf("%s: no %q in %s", c.args, c.want, &out)
		}
	}
	if b, err := os.ReadFile(page); err != nil || !bytes.Contains(b, []byte("<canvas")) {
		t.Errorf("exported page: %v", err)
	}
	for _, bad := range []string{"fly", "tui", "show", "graph -level moon -json", "graph -addr 0.0.0.0:0 -no-open", "graph -bad", "index -bad", "report -bad", "index -only [", "scip none.scip"} {
		if err := run(context.Background(), append([]string{"-C", dir}, strings.Fields(bad)...), nil, io.Discard, io.Discard); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
	if err := run(context.Background(), []string{"-C", filepath.Join(dir, "none"), "status"}, nil, io.Discard, io.Discard); err == nil {
		t.Error("a missing folder gives no error")
	}
}

func TestGraphServer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, []string{"-C", repo(t), "graph", "-no-open"}, nil, w, io.Discard)
		_ = w.Close()
	}()
	buf := make([]byte, 200)
	n, err := r.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.Copy(io.Discard, r) }()
	url, _, _ := strings.Cut(string(buf[:n]), "#")
	res, err := http.Get(url + "api/graph?level=symbol")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if !strings.Contains(string(b), "Alpha") {
		t.Errorf("%s", b)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Error("the server does not stop")
	}
}

func TestMCP(t *testing.T) {
	x, err := core.Open(repo(t))
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cr, sw := io.Pipe()
	sr, cw := io.Pipe()
	go func() { _ = serveMCP(ctx, x, sr, sw) }()
	c, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, &mcp.IOTransport{Reader: cr, Writer: cw}, nil)
	if err != nil {
		t.Fatal(err)
	}
	tools, err := c.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 1 {
		t.Fatalf("%+v %v", tools, err)
	}
	r, err := c.CallTool(ctx, &mcp.CallToolParams{Name: "shrews", Arguments: map[string]any{"q": []string{"show Beta", "refs Beta", "fly"}}})
	if err != nil {
		t.Fatal(err)
	}
	text := r.Content[0].(*mcp.TextContent).Text
	for _, w := range []string{"## show Beta", "func Beta() {}", "in Alpha", "error: "} {
		if !strings.Contains(text, w) {
			t.Errorf("no %q in %s", w, text)
		}
	}
}

func TestConnect(t *testing.T) {
	x := &core.Index{}
	var b bytes.Buffer
	connect(x, &b, nil)
	x.Log("%s: started", "parse")
	if x.Live != nil || b.String() != "shrews: parse: started\n" {
		t.Errorf("not a terminal: %q", &b)
	}
	b.Reset()
	connect(x, &b, func() int { return 16 })
	x.Live(core.State{N: 1, Phase: "0123456789"})
	x.Live(core.State{})
	x.Log("done")
	if want := "\rshrews: 0123456\r" + strings.Repeat("\r               \r", 2) + "shrews: done\n"; b.String() != want {
		t.Errorf("terminal: %q, want %q", &b, want)
	}
}

// TestStatusOfOtherProcess runs itself again as the index process.
func TestStatusOfOtherProcess(t *testing.T) {
	if dir := os.Getenv("SHREWS_TEST_INDEX"); dir != "" {
		x, err := core.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		x.Log = func(f string, a ...any) {
			if a[0] == "[2/5] parse" {
				os.Stdout.WriteString("ready\n")
				select {} // the phase never ends
			}
		}
		_, _ = x.Update(context.Background(), true)
		return
	}
	dir := repo(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestStatusOfOtherProcess$")
	cmd.Env = append(os.Environ(), "SHREWS_TEST_INDEX="+dir)
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill() //nolint:errcheck // usually it is dead
	if _, err := io.ReadFull(out, make([]byte, 6)); err != nil {
		t.Fatal(err)
	}
	status := func(want string) {
		t.Helper()
		var b bytes.Buffer
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := run(ctx, []string{"-C", dir, "status"}, nil, &b, io.Discard); err != nil {
			t.Fatal(err)
		}
		if !regexp.MustCompile(want).MatchString(b.String()) {
			t.Errorf("no %q in %s", want, &b)
		}
	}
	if err := run(context.Background(), []string{"-C", dir, "clean"}, nil, io.Discard, io.Discard); err == nil {
		t.Error("clean deletes an index that another process writes")
	}
	status(`^index running \(process \d+\): \[2/5\] parse: 0/1 files \(0%\), 0 files/s, 0s; last update \d+s ago\nroot `)
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	status("^the index process \\d+ died in \\[2/5\\] parse.* Run `shrews index` again\nroot ")
	if err := run(context.Background(), []string{"-C", dir, "index"}, nil, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	status(`^root .*\nfiles 1,`)
}

func TestClean(t *testing.T) {
	dir := repo(t)
	for _, c := range []struct{ args, want string }{
		{"clean", "no index in"}, {"index", "1 updated"}, {"clean", "deleted"}, {"--clean", "no index in"}, {"index", "1 updated"},
	} {
		var out bytes.Buffer
		if err := run(context.Background(), []string{"-C", dir, c.args}, nil, &out, io.Discard); err != nil || !strings.Contains(out.String(), c.want) {
			t.Errorf("%s: %v, no %q in %s", c.args, err, c.want, &out)
		}
		if c.args != "index" && exists(dir, ".shrews/index.db") {
			t.Errorf("%s: the index is there", c.args)
		}
	}
	if err := run(context.Background(), []string{"-C", dir, "clean", "src"}, nil, io.Discard, io.Discard); err == nil || !exists(dir, ".shrews/index.db") {
		t.Errorf("clean with an argument: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".shrews", "lock.db"), []byte("damaged"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), []string{"-C", dir, "clean"}, nil, io.Discard, io.Discard); err != nil || exists(dir, ".shrews/index.db") || !exists(dir, ".shrews/config.yaml") || !exists(dir, "a.go") {
		t.Errorf("damaged lock file: %v", err)
	}
}
