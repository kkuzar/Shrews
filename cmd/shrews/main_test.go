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
		{"graph -json", `"level":"dir"`}, {"graph -new -json", `"level":"dir"`}, {"graph Beta -json", `"level":"symbol"`}, {"graph -html " + page, "nodes"},
		{"status -skipped", "0 files are larger than max-size (2 MB)"}, {"report", "refs"}, {"report -bench", "calls that fit several definitions"}, {"report -delete", ""}, {"report", "Nothing was sent"},
	} {
		var out bytes.Buffer
		var wantErr error
		if c.args == "s Alpha" { // the partial index is empty
			wantErr = errNoMatch
		}
		if err := run(context.Background(), append([]string{"-C", dir}, strings.Fields(c.args)...), nil, &out, io.Discard); err != wantErr {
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

func TestAgentGuidance(t *testing.T) {
	var out bytes.Buffer
	if err := run(context.Background(), []string{"agents"}, nil, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"shrews show A B C", "shrews refs NAME", "shrews find WORDS", "Type.name", "path/to/file:name", "use `rg` or read the file directly"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in %s", want, &out)
		}
	}
	if strings.Contains(out.String(), "before grep") {
		t.Errorf("unconditional search guidance in %s", &out)
	}
}

func TestMergeCommand(t *testing.T) {
	dir := repo(t)
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", args, out)
		}
	}
	git("init", "-q", "-b", "main")
	git("add", "a.go")
	git("commit", "-qm", "x")
	git("checkout", "-qb", "work")
	git("rm", "-q", "a.go")
	at := dir
	for _, c := range []struct{ args, out, log string }{
		{"index", "0 files", "branch main: 1 files differ"},
		{"show Alpha -in main", "func Alpha() { Beta() }", ""},
		{"graph -json -level symbol -in main", `"name":"Alpha"`, ""},
		{"branch side", "", ""},
		{"index -branches", "0 files", "branch main: 1 files differ"},
		{"worktree tree", "", ""},
		{"index", "1 files", "this worktree uses the index in"},
		{"graph -json -level symbol", `"name":"Alpha"`, ""},
		{"status", "with 1 files of its own", ""},
		{"main", "", ""},
		{"index -branches=false", "0 files", ""},
		{"merge", "merge main into the current branch: 0 commits", ""},
	} {
		switch c.args {
		case "branch side":
			git("branch", "side", "main")
			continue
		case "worktree tree":
			at = filepath.Join(t.TempDir(), "tree")
			git("worktree", "add", "-q", at, "main")
			continue
		case "main":
			at = dir
			continue
		}
		var out, log bytes.Buffer
		if err := run(context.Background(), append([]string{"-C", at}, strings.Fields(c.args)...), nil, &out, &log); err != nil {
			t.Errorf("%s: %v", c.args, err)
		}
		if !strings.Contains(out.String(), c.out) || !strings.Contains(log.String(), c.log) {
			t.Errorf("%s: %s\n%s", c.args, &out, &log)
		}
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

func TestTerminal(t *testing.T) {
	dir, in := repo(t), strings.NewReader("y\n")
	var out, log bytes.Buffer
	old := isTerminal
	isTerminal = func(v any) bool { return v == any(in) || v == any(&out) }
	t.Cleanup(func() { isTerminal = old })
	ask := func(args string) (string, string) {
		t.Helper()
		out.Reset()
		log.Reset()
		var wantErr error
		if args == "refs nothing" {
			wantErr = errNoMatch
		}
		if err := run(t.Context(), append([]string{"-C", dir}, strings.Fields(args)...), in, &out, &log); err != wantErr {
			t.Fatalf("%s: %v", args, err)
		}
		return out.String(), log.String()
	}
	for _, c := range []struct{ args, out, log string }{
		{"", "✓ Ready  1 files, ", ""}, {"", "✓ Up to date  1 files, ", ""}, {"index", "✓ Up to date", ""},
		{"index -exclude zzz", "(the index is partial: without zzz)", ""}, {"index -all", "✓", ""},
		{"status", "files 1", "Explore: shrews tui"},
		{"refs Beta", "in Alpha", "See the graph: shrews graph Beta"}, {"calls Beta", "called by 1", "See the graph: shrews graph Beta"},
		{"show Beta", "func Beta", ""}, {"refs nothing", "no use", ""},
	} {
		o, l := ask(c.args)
		if !strings.Contains(o, c.out) || !strings.Contains(l, c.log) || c.log == "" && strings.Contains(l, "graph") {
			t.Errorf("%q: %s\n%s", c.args, o, l)
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, ".shrews", "log.jsonl"))
	if n := bytes.Count(b, []byte(`"cmd":1,`)); err != nil || n != 5 {
		t.Errorf("%d updates for 5 commands, %v", n, err)
	}
	isTerminal = func(any) bool { return false }
	if _, l := ask("refs Beta"); strings.Contains(l, "graph") {
		t.Errorf("a hint in a pipe: %s", l)
	}
	if o, _ := ask("index"); !strings.HasPrefix(o, "1 files: 0 updated") {
		t.Errorf("a pipe: %s", o)
	}
}

func TestResult(t *testing.T) {
	s := result(core.Stats{Files: 9, Updated: 9, Failed: 1, TooLarge: 2, MaxSize: 2 << 20, Out: 3}, 369*time.Second, "", false)
	for _, want := range []string{"✓ Ready  9 files, 6m9s\n", "! 1 files do not parse", "! 2 files are larger", "left out: 3 folders and files", "shrews tui", "shrews scip"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in %s", want, s)
		}
	}
	if s := result(core.Stats{Removed: 1}, 1234*time.Millisecond, "", true); !strings.Contains(s, "0 files, 1.2s\n") || strings.Contains(s, "scip") {
		t.Error(s)
	}
}

func TestIndexAdd(t *testing.T) {
	dir := repo(t)
	if err := os.MkdirAll(filepath.Join(dir, "lib", "p"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{".gitignore": "lib\n", "lib/p/i.js": "x"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct{ args, want string }{
		{"index", "2 files"}, {"index -only lib", "! -only lib finds no file"}, {"index -only none", "0 files"},
		{"index -all -add lib/p", "3 files"}, {"index -add lib/p", "3 files"}, {"index -only a.go", "2 files"}, {"index -all", "2 files"},
	} {
		var out bytes.Buffer
		if err := run(t.Context(), append([]string{"-C", dir}, strings.Fields(c.args)...), nil, &out, io.Discard); err != nil || !strings.Contains(out.String(), c.want) {
			t.Errorf("%s: %v, no %q in %s", c.args, err, c.want, &out)
		}
	}
	if err := run(t.Context(), []string{"-C", dir, "index", "-add", ".."}, nil, io.Discard, io.Discard); err == nil {
		t.Error("a folder outside the repository gives no error")
	}
}

func TestExitCodes(t *testing.T) {
	if args := os.Getenv("SHREWS_EXIT_TEST"); args != "" {
		os.Args = append([]string{"shrews"}, strings.Fields(args)...)
		main()
		os.Exit(0)
	}
	dir := repo(t)
	for args, want := range map[string]int{
		"s Alpha": 0, "show Missing Beta": 0, "show Alpha Missing": 0,
		"s Missing": 1, "find Missing": 1, "refs Missing": 1, "show Missing": 1, "calls Missing": 1,
		"s file:[": 2, "show": 2, "invalid": 2,
	} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestExitCodes$")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "SHREWS_EXIT_TEST="+args)
		out, err := cmd.CombinedOutput()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != want {
			t.Errorf("%s: %v, want exit %d: %s", args, err, want, out)
		}
	}
}
