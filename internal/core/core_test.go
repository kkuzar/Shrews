package core

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/scip-code/scip/bindings/go/scip"
	"google.golang.org/protobuf/proto"
)

var repo = map[string]string{
	"store/store.go": "package store\n\n// Open reads the configuration file from disk.\nfunc Open(p string) error {\n\treturn check(p)\n}\n\nfunc check(p string) error { return nil }\n",
	"main.go":        "package main\n\nimport \"x/store\"\n\nfunc main() {\n\tstore.Open(\"a\")\n}\n",
	"py/tool.py":     "def Open():\n    pass\n\ndef run():\n    Open()\n",
	"README.md":      "# Demo\n\nHow to brew coffee.\n",
	"blob.bin":       "a\x00b Open",
}

func write(t *testing.T, root, name, text string) {
	t.Helper()
	p := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func setup(t *testing.T) *Index {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for n, s := range repo {
		write(t, root, n, s)
	}
	x, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = x.Close() })
	update(t, x, true)
	return x
}

func update(t *testing.T, x *Index, full bool) Stats {
	t.Helper()
	st, err := x.Update(context.Background(), full)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func ask(t *testing.T, x *Index, args ...string) string {
	t.Helper()
	var b bytes.Buffer
	if err := x.Run(context.Background(), &b, args); err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	return b.String()
}

func has(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("no %q in:\n%s", w, got)
		}
	}
}

func hasNot(t *testing.T, got string, bad ...string) {
	t.Helper()
	for _, w := range bad {
		if strings.Contains(got, w) {
			t.Errorf("unwanted %q in:\n%s", w, got)
		}
	}
}

func TestQuestions(t *testing.T) {
	x := setup(t)
	has(t, ask(t, x, "s", "store.Open"), "main.go", "6 store.Open")
	has(t, ask(t, x, "s", "Open", "-file:py"), "main.go")
	hasNot(t, ask(t, x, "s", "Open", "-file:py"), "tool.py")
	has(t, ask(t, x, "s", "nothing_here"), "no match")
	has(t, ask(t, x, "s", "Open", "-n", "1"), "(1 of ")

	if got := ask(t, x, "find", "read config files"); !strings.HasPrefix(got, "store/store.go:4-6 func Open(p string) error") {
		t.Errorf("find: %s", got)
	}
	has(t, ask(t, x, "find", "coffee"), "README.md:1-")
	has(t, ask(t, x, "find", "the of"), "no match")

	has(t, ask(t, x, "show", "store.go:Open"), "store/store.go:3-6 function Open", "// Open reads", "return check(p)")
	has(t, ask(t, x, "show", "store/store.go:5"), "function Open")
	has(t, ask(t, x, "show", "Open", "-n", "1"), "1 more with this name")
	has(t, ask(t, x, "show", "store/store.go"), "  4-6 func Open", "  8 func check")
	has(t, ask(t, x, "show", "configuration"), "no definition", "similar:", "func Open")
	has(t, ask(t, x, "show", "main", "check"), "func main", "func check")

	has(t, ask(t, x, "refs", "Open"), "2 uses in 2 files [syntax] the name has 2 definitions", "in main", "in run")
	has(t, ask(t, x, "refs", "coffee"), "[text]", "README.md:3")

	// Go and Python have an Open each; a language never links to the other one.
	got := ask(t, x, "calls", "store.go:Open")
	has(t, got, "calls 1\n  store/store.go:8 check [syntax]", "called by 1\n  main.go:5 main")
	hasNot(t, got, "tool.py")
}

func TestSameNames(t *testing.T) {
	x := setup(t)
	write(t, x.Root, "g/a.go", "package g\n\ntype graph struct{}\n\ntype A struct{}\n\ntype B struct{}\n\nfunc (a A) graph() graph { return a.graph() }\nfunc (a A) top() { a.graph(); a.stop() }\nfunc (a A) stop() {}\nfunc (b B) stop() {}\nfunc free() { stop() }\n")
	write(t, x.Root, "g/a_test.go", "package g\n\n// brew the kettle\nfunc TestBrew() {}\n")
	write(t, x.Root, "g/b.go", "package g\n\n// brew the kettle\nfunc brew() {}\n")
	update(t, x, false)
	has(t, ask(t, x, "calls", "A.graph"), "called by 1\n  g/a.go:10 A.top")
	has(t, ask(t, x, "calls", "A.stop"), "called by 1\n  g/a.go:10 A.top") // the same receiver type decides
	has(t, ask(t, x, "calls", "free"), "calls 0")                          // two candidates: no guess
	if got := ask(t, x, "find", "brew kettle"); !strings.HasPrefix(got, "g/b.go") {
		t.Errorf("a test ranks first:\n%s", got)
	}
	if got := ask(t, x, "find", "brew kettle test"); !strings.HasPrefix(got, "g/a_test.go") {
		t.Errorf("the test must rank first:\n%s", got)
	}
}

func TestErrors(t *testing.T) {
	x := setup(t)
	for _, args := range [][]string{{}, {"show"}, {"fly", "a"}, {"s", "("}} {
		if err := x.Run(context.Background(), &bytes.Buffer{}, args); err == nil {
			t.Errorf("%v: no error", args)
		}
	}
}

func TestAnswersFollowEdits(t *testing.T) {
	x := setup(t)
	if st := update(t, x, false); st.Updated+st.Removed != 0 {
		t.Errorf("nothing changed, but %+v", st)
	}
	write(t, x.Root, "store/store.go", "package store\n\n\n\nfunc Renamed(p string) error { return nil }\n")
	write(t, x.Root, "new.go", "package main\n\nfunc fresh() { Renamed() }\n")
	if err := os.Remove(filepath.Join(x.Root, "main.go")); err != nil {
		t.Fatal(err)
	}
	if st := update(t, x, false); st.Updated != 2 || st.Removed != 2 {
		t.Errorf("got %+v", st)
	}
	has(t, ask(t, x, "s", "Renamed"), "store/store.go", "5 func Renamed", "new.go")
	has(t, ask(t, x, "s", "store.Open"), "no match")
	has(t, ask(t, x, "calls", "Renamed"), "new.go:3 fresh")
	has(t, ask(t, x, "refs", "check"), "no use")
	hasNot(t, ask(t, x, "find", "read configuration"), "store.go")
	update(t, x, true)
	has(t, ask(t, x, "s", "Renamed"), "store/store.go", "new.go")
	if d, _ := filepath.Glob(filepath.Join(x.Root, dirName, "zoekt-*")); len(d) != 1 {
		t.Errorf("old text index stays: %v", d)
	}
}

func TestLargeFile(t *testing.T) {
	x := setup(t)
	var b strings.Builder
	for i := range 60_000 { // more different trigrams than the default limit of Zoekt
		b.WriteString(strconv.FormatInt(int64(i)*7919+1_000_000, 36) + "\n")
	}
	write(t, x.Root, "big.txt", b.String()+"needle_in_big\n")
	for _, full := range []bool{false, true} { // from memory, then from the shards
		update(t, x, full)
		has(t, ask(t, x, "s", "needle_in_big"), "big.txt\n  60001 ")
	}
}

func scipFile(t *testing.T, x *Index) string {
	t.Helper()
	const open, check = "go gomod x v1 `x/store`/Open().", "go gomod x v1 `x/store`/check()."
	occ := func(line, col int32, sym string, def bool) *scip.Occurrence {
		o := &scip.Occurrence{Range: []int32{line, col, col + 4}, Symbol: sym}
		if line%2 == 1 { // the new format of a range
			o.Range = nil
			o.SetSourceRange(scip.Range{Start: scip.Position{Line: line, Character: col}, End: scip.Position{Line: line, Character: col + 4}})
		}
		if def {
			o.SymbolRoles = int32(scip.SymbolRole_Definition)
		}
		return o
	}
	b, err := proto.Marshal(&scip.Index{
		Metadata: &scip.Metadata{ProjectRoot: "file://" + filepath.ToSlash(x.Root)},
		Documents: []*scip.Document{
			{RelativePath: "main.go", Occurrences: []*scip.Occurrence{occ(5, 7, open, false), occ(5, 1, "local 1", false)}},
			{RelativePath: "store/store.go", Occurrences: []*scip.Occurrence{occ(3, 5, open, true), occ(4, 8, check, false), occ(7, 5, check, true)}},
			{RelativePath: "py/tool.py", Occurrences: []*scip.Occurrence{{Symbol: open}}}, // no range: not usable
			{RelativePath: "gone.go", Occurrences: []*scip.Occurrence{occ(0, 0, open, false)}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(x.Root, "index.scip")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Second)
	if err := os.Chtimes(p, later, later); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSCIP(t *testing.T) {
	x := setup(t)
	if err := x.ImportSCIP(context.Background(), scipFile(t, x)); err != nil {
		t.Fatal(err)
	}
	got := ask(t, x, "refs", "store.go:Open")
	has(t, got, "main.go\n  in main\n    6 store.Open", "[1 exact, others syntax: marked ~]")
	has(t, ask(t, x, "refs", "check"), "1 uses in 1 files [exact]", "in Open")
	has(t, ask(t, x, "calls", "store.go:Open"), "check [exact]", "main.go:5 main [exact]")
	g, err := x.Graph(context.Background(), "file", "", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Edges) != 1 || g.Edges[0].P != "exact" {
		t.Errorf("edges %+v", g.Edges)
	}

	// An edit above the definition moves it. The exact uses in the other files must stay.
	write(t, x.Root, "store/store.go", "package store\n\n\n\n\n\n\n"+strings.TrimPrefix(repo["store/store.go"], "package store\n"))
	update(t, x, false)
	has(t, ask(t, x, "refs", "store.go:Open"), "  in main\n    6 store.Open")
	write(t, x.Root, "store/store.go", repo["store/store.go"])
	update(t, x, false)
	if err := x.ImportSCIP(context.Background(), scipFile(t, x)); err != nil {
		t.Fatal(err)
	}

	// An edit makes the exact data of that file wrong, so the file goes back to syntax data.
	write(t, x.Root, "main.go", "package main\n\n\n\n\n\nfunc main() { Open(1) }\n")
	update(t, x, false)
	has(t, ask(t, x, "calls", "store.go:Open"), "main.go:7 main [syntax]")

	if err := x.ImportSCIP(context.Background(), filepath.Join(x.Root, "none.scip")); err == nil {
		t.Error("a missing file gives no error")
	}
	has(t, ask(t, x, "refs", "check"), "[exact]") // the failed import changed nothing
}

func TestGraph(t *testing.T) {
	x := setup(t)
	ctx := context.Background()
	for _, c := range []struct {
		level, focus string
		limit        int
		nodes, edges int
		cut          bool
	}{
		{"dir", "", 0, 3, 1, false}, {"file", "", 0, 3, 1, false}, {"file", "store", 0, 2, 1, false}, {"file", "", 1, 1, 0, true},
		{"symbol", "", 0, 5, 3, false}, {"symbol", "check", 0, 2, 1, false}, {"symbol", "py/tool.py", 0, 2, 1, false}, {"symbol", "store", 0, 3, 2, false},
	} {
		g, err := x.Graph(ctx, c.level, c.focus, 1, c.limit)
		if err != nil {
			t.Fatal(err)
		}
		if len(g.Nodes) != c.nodes || len(g.Edges) != c.edges || g.Truncated != c.cut {
			t.Errorf("%s %q: %d nodes, %d edges, cut %v; want %+v", c.level, c.focus, len(g.Nodes), len(g.Edges), g.Truncated, c)
		}
	}
	deep, err := x.Graph(ctx, "symbol", "check", 2, 0)
	if err != nil || len(deep.Nodes) != 3 {
		t.Errorf("depth 2: %+v %v", deep, err)
	}
	for _, bad := range [][2]string{{"planet", ""}, {"symbol", "nobody"}, {"symbol", "id:999"}} {
		if _, err := x.Graph(ctx, bad[0], bad[1], 1, 0); err == nil {
			t.Errorf("%v: no error", bad)
		}
	}
	ns, err := x.Search(ctx, "chec")
	if err != nil || len(ns) == 0 || ns[0].Name != "check" {
		t.Fatalf("search: %+v %v", ns, err)
	}
	if d, text, err := x.Source(ctx, ns[0].ID); err != nil || d.Line != 8 || !strings.HasPrefix(text, "func check") {
		t.Errorf("source: %+v %q %v", d, text, err)
	}
	if _, _, err := x.Source(ctx, 999); err == nil {
		t.Error("no error for a wrong id")
	}
}

func TestGitIgnoreAndRoot(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	x := setup(t)
	if out, err := exec.Command("git", "init", "-q", x.Root).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	write(t, x.Root, ".gitignore", "py/\n")
	update(t, x, false)
	hasNot(t, ask(t, x, "refs", "Open"), "tool.py")
	if r, err := FindRoot(filepath.Join(x.Root, "store")); err != nil || r != x.Root {
		t.Errorf("root %q %v, want %q", r, err, x.Root)
	}
	out, err := exec.Command("git", "-C", x.Root, "status", "--porcelain").Output()
	if err != nil || strings.Contains(string(out), dirName) {
		t.Errorf("Git sees the index: %s %v", out, err)
	}
}

func TestStatusAndIndexers(t *testing.T) {
	x := setup(t)
	s, err := x.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	has(t, s, "files 5", "go 2", "python 1", "parse failures: 0")

	var log strings.Builder
	x.Log = func(f string, _ ...any) { log.WriteString(f) }
	t.Setenv("PATH", "")
	if err := x.RunIndexers(context.Background()); err == nil {
		t.Error("no indexer and no file must give an error")
	}
	scipFile(t, x)
	if err := x.RunIndexers(context.Background()); err != nil {
		t.Errorf("index.scip in the root must be enough: %v", err)
	}
	has(t, log.String(), "skipped", "not installed")
}

func TestOldFormat(t *testing.T) {
	x := setup(t)
	if _, err := x.db.Exec("PRAGMA user_version=99"); err != nil {
		t.Fatal(err)
	}
	if y, err := Open(x.Root); err == nil {
		_ = y.Close()
		t.Error("a different format gives no error")
	}
}
