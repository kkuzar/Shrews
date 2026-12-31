package core

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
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

	has(t, ask(t, x, "show", "store.go:Open"), "store/store.go:4-6 function Open (text from line 3)\n// Open reads", "// Open reads", "return check(p)")
	has(t, ask(t, x, "show", "store/store.go:5"), "function Open")
	has(t, ask(t, x, "show", "Open", "-n", "1"), "1 more with this name")
	has(t, ask(t, x, "show", "store/store.go"), "  4-6 func Open", "  8 func check")
	has(t, ask(t, x, "show", "configuration"), "no definition", "similar:", "func Open")
	has(t, ask(t, x, "show", "main", "check"), "func main", "func check")

	has(t, ask(t, x, "refs", "Open"), "2 uses in 2 files [syntax]\n! 2 definitions have the name Open", "in main", "in run")
	has(t, ask(t, x, "refs", "coffee"), "[text]", "README.md:3")

	// Go and Python have an Open each; a language never links to the other one.
	got := ask(t, x, "calls", "store.go:Open")
	has(t, got, "calls 1\n  store/store.go:8 check [syntax]", "called by 1\n  main.go:5 main")
	hasNot(t, got, "tool.py")
}

func TestCommonName(t *testing.T) {
	x := setup(t)
	write(t, x.Root, "first.go", `package p
type A int
type B int
type C int
func (A) Update() { aOnly() }
func (B) Update() {}
func (C) Update() {}
func aOnly() {}
func caller(a A) { a.Update() }
`)
	write(t, x.Root, "second.go", `package p
type D int
type E int
type F int
func (D) Update() {}
func (E) Update() {}
func (F) Update() {}
`)
	update(t, x, false)

	for _, cmd := range []string{"show", "refs", "calls"} {
		got := ask(t, x, cmd, "Update")
		has(t, got, "6 definitions of Update in 2 files", "first.go (3)", "second.go (3)", "Type.Update", "first.go:Update", "-n N")
		hasNot(t, got, "func (A) Update()", "in caller", "called by")
		hasNot(t, ask(t, x, cmd, "Update", "-n", "1"), "definitions of Update in")
	}

	got := ask(t, x, "show", "Update", "A.Update")
	has(t, got, "6 definitions of Update", "method A.Update", "func (A) Update() { aOnly() }")
	hasNot(t, got, "func (D) Update()")

	got = ask(t, x, "refs", "first.go:Update")
	has(t, got, "def first.go:", "in caller")
	hasNot(t, got, "def second.go:")

	got = ask(t, x, "calls", "A.Update")
	has(t, got, "func (A) Update()", "aOnly [syntax]")
	hasNot(t, got, "second.go:")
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

// The closest definition wins; then the type of the user decides. Two that fit equally give no edge.
func TestResolvePlaces(t *testing.T) {
	x := setup(t)
	method := func(typ, name string) string { return "func (" + typ + ") " + name + "() {}\n" }
	write(t, x.Root, "a/t.go", "package a\n\n"+method("T", "Far")+method("T", "Twice"))
	write(t, x.Root, "b/u.go", "package b\n\n"+method("U", "Far")+method("U", "Twice")+method("U", "Near"))
	write(t, x.Root, "d/t.go", "package d\n\n"+method("T", "Twice")+method("U", "Side"))
	write(t, x.Root, "c/near.go", "package c\n\n"+method("T", "Side")+method("V", "Side")+method("W", "Near"))
	write(t, x.Root, "c/more.go", "package c\n\n"+method("W", "Near")+method("V", "Near"))
	write(t, x.Root, "c/use.go", "package c\n\nfunc (T) run() { x.Far(); x.Twice(); x.Side() }\nfunc (W) walk() { x.Near(); x.Far() }\nfunc (V) go1() { x.Near(); New(T{}) }\n")
	update(t, x, false)
	got := ask(t, x, "calls", "T.run")
	has(t, got, "calls 2\n", "a/t.go:3 T.Far", "c/near.go:3 T.Side", "+ 1 calls to a name with several definitions")
	has(t, ask(t, x, "calls", "W.walk"), "calls 0\n", "+ 2 calls") // two W.Near in the folder, no W.Far
	has(t, ask(t, x, "calls", "V.go1"), "calls 1\n", "c/more.go:4 V.Near")
	g, err := x.Graph(t.Context(), "symbol", "", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Edges) != 6 { // 3 of the first files
		t.Errorf("%+v", g.Edges)
	}
}

func TestErrors(t *testing.T) {
	x := setup(t)
	for _, args := range [][]string{{}, {"show"}, {"fly", "a"}, {"s", "case:maybe"}, {"s", "file:[", "Open("}} {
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

// exactRepo has two methods with one name, and SCIP data that tells them apart.
func exactRepo(t *testing.T) *Index {
	x := setup(t)
	write(t, x.Root, "m/a.go", "package m\n\nfunc use(t T, u U) {\n\tt.Close()\n\tu.Close()\n\tHelper()\n}\n")
	write(t, x.Root, "m/b.go", "package m\n\ntype T struct{}\n\nfunc (T) Close() {}\n\ntype U struct{}\n\nfunc (U) Close() {}\n\nfunc Helper() {}\n")
	update(t, x, true)
	const pre = "go gomod x v1 `x/m`/"
	occ := func(line, col, end int32, sym string, role scip.SymbolRole) *scip.Occurrence {
		o := &scip.Occurrence{Symbol: pre + sym, SymbolRoles: int32(role)}
		o.SetSourceRange(scip.Range{Start: scip.Position{Line: line, Character: col}, End: scip.Position{Line: line, Character: end}})
		return o
	}
	def := scip.SymbolRole_Definition
	b, err := proto.Marshal(&scip.Index{Metadata: &scip.Metadata{}, Documents: []*scip.Document{
		{RelativePath: "m/a.go", Occurrences: []*scip.Occurrence{occ(3, 3, 8, "T#Close().", 0), occ(4, 3, 8, "U#Close().", 0), occ(5, 1, 7, "Helper().", 0)}},
		{RelativePath: "m/b.go", Occurrences: []*scip.Occurrence{occ(4, 9, 14, "T#Close().", def), occ(8, 9, 14, "U#Close().", def), occ(10, 5, 11, "Helper().", def)}},
	}})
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
	if err := x.ImportSCIP(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	return x
}

// `calls` reads the edges of one definition, the view those of many, and the stored map all of them. They must agree.
func TestNearAndMap(t *testing.T) {
	x := exactRepo(t)
	ctx := t.Context()
	write(t, x.Root, "m/d.go", "package m\n\nfunc extra(t T) { t.Close(); Helper(); extra(t); use(t, U{}) }\n\nvar scope = extra\n")
	check := func() {
		t.Helper()
		update(t, x, false)
		ds, err := x.defs(ctx, "WHERE d.kind<>'file'")
		if err != nil {
			t.Fatal(err)
		}
		all, err := x.near(ctx, ds, nil)
		if err != nil {
			t.Fatal(err)
		}
		var want, got []edge
		names := map[string]bool{}
		for _, d := range ds {
			names[d.Name] = true
			g, err := x.near(ctx, []Def{d}, nil)
			if err != nil {
				t.Fatal(err)
			}
			want = append(want, g.out[d.ID]...)
			if !slices.Equal(g.in[d.ID], all.in[d.ID]) || !slices.Equal(g.out[d.ID], all.out[d.ID]) || g.unsure[d.ID] != all.unsure[d.ID] || g.maybe[d.Name] != all.maybe[d.Name] {
				t.Errorf("%s %s:\n one %v %v\n all %v %v", d.File, d.full(), g.in[d.ID], g.out[d.ID], all.in[d.ID], all.out[d.ID])
			}
		}
		out, err := x.near(ctx, ds, names)
		if err != nil || !maps.EqualFunc(out.out, all.out, slices.Equal[[]edge]) {
			t.Errorf("only the edges from ds:\n%v\n%v %v", out.out, all.out, err)
		}
		g, err := x.Graph(ctx, "symbol", "", 1, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range g.Edges {
			got = append(got, edge{e.S, e.T, e.N, e.P == "exact"})
		}
		order := func(a, b edge) int { return cmp.Or(cmp.Compare(a.from, b.from), cmp.Compare(a.to, b.to)) }
		slices.SortFunc(want, order)
		slices.SortFunc(got, order)
		if len(want) < 5 || !slices.Equal(want, got) {
			t.Errorf("near %v\n map %v", want, got)
		}
		for _, n := range g.Nodes {
			if n.In != len(all.in[n.ID]) || n.Out != len(all.out[n.ID]) {
				t.Errorf("%s: %d in, %d out, want %d and %d", n.Name, n.In, n.Out, len(all.in[n.ID]), len(all.out[n.ID]))
			}
		}
	}
	check()
	write(t, x.Root, "m/b.go", "package m\n\ntype T struct{}\n\nfunc (T) Close() { Helper() }\n\ntype U struct{}\n\nfunc (U) Close() {}\n")
	write(t, x.Root, "m/e.go", "package m\n\nfunc Helper() {}\n") // Helper moved: exact and syntax edges together
	check()
}

func TestExactAfterEdits(t *testing.T) {
	x := exactRepo(t)
	check := func(label string) {
		t.Helper()
		got := ask(t, x, "refs", "T.Close")
		has(t, got, "1 uses in 1 files [exact]", "4 t.Close()")
		hasNot(t, got, "u.Close()")
		has(t, ask(t, x, "calls", "U.Close"), "called by 1\n  m/a.go:3 use [exact]")
		if t.Failed() {
			t.Fatal(label)
		}
	}
	check("fresh")
	src, _ := os.ReadFile(filepath.Join(x.Root, "m/b.go"))
	moved := strings.Replace(string(src), "package m\n", "package m\n"+strings.Repeat("\n", 40), 1)
	write(t, x.Root, "m/b.go", moved)
	update(t, x, false)
	check("lines moved")

	// The same content with a new time keeps the exact data.
	write(t, x.Root, "m/b.go", moved)
	if st := update(t, x, false); st.Updated != 0 {
		t.Errorf("same content read again: %+v", st)
	}
	a, _ := os.ReadFile(filepath.Join(x.Root, "m/a.go"))
	write(t, x.Root, "m/a.go", string(a))
	update(t, x, false)
	check("touched")

	// The definitions go to a new file: the uses must stay visible, as syntax data.
	if err := os.Rename(filepath.Join(x.Root, "m/b.go"), filepath.Join(x.Root, "m/c.go")); err != nil {
		t.Fatal(err)
	}
	update(t, x, false)
	has(t, ask(t, x, "calls", "Helper"), "called by 1\n  m/a.go:3 use [syntax]")
	has(t, ask(t, x, "refs", "Helper"), "[syntax]", "6 Helper()")
	has(t, ask(t, x, "refs", "T.Close"), "[syntax]", "4 t.Close()", "5 u.Close()")
}

func TestParallelProcesses(t *testing.T) {
	x := setup(t)
	for round := range 4 {
		write(t, x.Root, "a.txt", fmt.Sprintf("round_%d", round))
		var wg sync.WaitGroup
		for range 4 { // each Index has its own connections, as a separate process has
			wg.Go(func() {
				y, err := Open(x.Root)
				if err != nil {
					t.Error(err)
					return
				}
				defer y.Close()
				if _, err := y.Update(context.Background(), true); err != nil {
					t.Error(err)
				}
				if h, _, err := y.Text(context.Background(), fmt.Sprintf("round_%d", round)); err != nil || len(h) != 1 {
					t.Errorf("round %d: %v %v", round, h, err)
				}
			})
		}
		wg.Wait()
	}
	if err := os.RemoveAll(filepath.Dir(x.shards(context.Background())[0])); err != nil {
		t.Fatal(err)
	}
	if _, _, err := x.Text(context.Background(), "round_3"); err == nil {
		t.Error("lost shards must give an error, not an empty answer")
	}
	update(t, x, false)
	has(t, ask(t, x, "s", "round_3"), "a.txt")
}

func TestLockStopsWithContext(t *testing.T) {
	x := setup(t)
	unlock, err := x.lock(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	has(t, ask(t, x, "show", "check"), "func check") // questions do not need the lock
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := x.lock(ctx, true); err == nil {
		t.Error("two owners of one lock")
	}
	unlock()
}

func TestUnreadableFile(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs file permissions")
	}
	x := setup(t)
	write(t, x.Root, "secret.go", "package a\n\nfunc Hidden() {}\n")
	p := filepath.Join(x.Root, "secret.go")
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	if st := update(t, x, true); st.Failed != 1 {
		t.Errorf("%+v", st)
	}
	has(t, ask(t, x, "s", "store.Open"), "main.go")
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	update(t, x, false)
	has(t, ask(t, x, "show", "Hidden"), "func Hidden() {}")
	has(t, ask(t, x, "s", "Hidden"), "secret.go")
}

func TestOddPaths(t *testing.T) {
	for _, name := range []string{"c#", "q%41b", "a b", "[x]", "é+&="} {
		root := filepath.Join(t.TempDir(), name)
		write(t, root, "a.go", "package a\n\nfunc Alpha() {}\n")
		x, err := Open(root)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		update(t, x, true)
		has(t, ask(t, x, "s", "Alpha"), "a.go")
		if !fileExists(filepath.Join(root, dirName, "index.db")) {
			t.Errorf("%s: the database is somewhere else", name)
		}
		if err := x.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestShowByLine(t *testing.T) {
	x := setup(t)
	write(t, x.Root, "x/main.go", "package x\n\nfunc small() {}\nfunc b() {}\nfunc tiny() {}\n")
	write(t, x.Root, "y/other.go", "package y\n\nfunc one() {}\n")
	write(t, x.Root, "z/other.go", "package z\n\nfunc two() {}\n")
	update(t, x, false)
	got := ask(t, x, "show", "main.go:5")
	has(t, got, "main.go:5-7 function main")
	hasNot(t, got, "x/main.go")
	has(t, ask(t, x, "show", "other.go:3"), "func one", "func two")
}

func TestScope(t *testing.T) {
	x := setup(t)
	ctx := context.Background()
	paths := func() string {
		update(t, x, false)
		fs, err := x.files(ctx, "ORDER BY path")
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, f := range fs {
			out = append(out, f.path)
		}
		return strings.Join(out, " ")
	}
	for _, c := range []struct {
		s    Scope
		conf string
		want string
	}{
		{Scope{Include: []string{"./store"}}, "", "store/store.go"},
		{Scope{Include: []string{"store/", "*.py"}}, "", "py/tool.py store/store.go"},
		{Scope{Exclude: []string{"*.go", "blob.*"}}, "", "README.md py/tool.py"},
		{Scope{Exclude: []string{"*.go", "!main.go"}}, "", "README.md blob.bin main.go py/tool.py"},
		{Scope{}, "# team\ninclude *.go\nexclude /store\n", ".x main.go"},
		{Scope{Include: []string{"py"}}, "include *.go\n", ""},
		{Scope{}, "max-size 0.00004MB\n", "README.md blob.bin"},
		{Scope{}, "", "README.md blob.bin main.go py/tool.py store/store.go"},
	} {
		if err := os.WriteFile(filepath.Join(x.Root, ConfigName), []byte(c.conf), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := x.SetScope(ctx, c.s); err != nil {
			t.Fatal(err)
		}
		got := strings.TrimSpace(strings.Replace(paths(), ConfigName, "", 1))
		if want := strings.TrimPrefix(c.want, ".x "); got != want {
			t.Errorf("%+v %q\n got %s\nwant %s", c.s, c.conf, got, want)
		}
	}
	if err := x.SetScope(ctx, Scope{Include: []string{"py"}}); err != nil {
		t.Fatal(err)
	}
	update(t, x, false)
	has(t, ask(t, x, "s", "zzz"), "the index is partial: only py")
	if s, err := x.Status(ctx); err != nil || !strings.Contains(s, "partial index (shrews index): only py") {
		t.Error(s, err)
	}
	if err := x.SetScope(ctx, Scope{Include: []string{"[a"}}); err == nil {
		t.Error("a bad pattern gives no error")
	}
	for _, bad := range []string{"include", "colour red", "max-size big"} {
		write(t, x.Root, ConfigName, bad)
		if _, err := x.Update(ctx, false); err == nil || !strings.Contains(err.Error(), ConfigName+":1") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// The same tree must give the same files with Git and without Git.
func TestGitIgnoreRules(t *testing.T) {
	root := t.TempDir()
	write(t, root, LocalConfig, "exclude: []\n") // exercise system exclusions even with dot folders enabled
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "data"))
	for _, f := range []string{
		"sub/._a.go", ".DS_Store", ".Trashes/501/a", ".AppleDouble/a", "__MACOSX/a",
		"Thumbs.db", "ehthumbs_vista.db", "sub/DESKTOP.INI", "$RECYCLE.BIN/a", "System Volume Information/a",
		".Trash/1000/a", ".Trash-123/a", ".local/share/Trash/files/a", "data/Trash/files/a",
		".directory", ".nfs0123abcd", ".fuse_hidden0123abcd",
		"Trash/code", ".Trash-tools/code", ".nfsconfig",
	} {
		write(t, root, f, "x")
	}
	write(t, root, ".gitignore", "*.log\n!keep.log\n/build\nout/\ndocs/*.tmp\n# comment\n\\#odd\n")
	write(t, root, "sub/.gitignore", "local\n/top.txt\n")
	for _, f := range []string{"a.log", "keep.log", "build/x.go", "sub/build/x.go", "out/a.go", "sub/out/b.go", "docs/a.tmp", "docs/in/a.tmp", "#odd", "sub/local", "sub/deep/local/z", "local", "sub/top.txt", "sub/deep/top.txt", "main.go"} {
		write(t, root, f, "x\n")
	}
	list := func() string {
		x, err := Open(root)
		if err != nil {
			t.Fatal(err)
		}
		defer x.Close()
		l, err := x.list(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(slices.Sorted(maps.Keys(l.files)), " ")
	}
	plain := list()
	if want := ".Trash-tools/code .gitignore .nfsconfig Trash/code docs/in/a.tmp keep.log local main.go sub/.gitignore sub/build/x.go sub/deep/top.txt"; plain != want {
		t.Errorf("without Git\n got %s\nwant %s", plain, want)
	}
	git(t, root, "init", "-q")
	if got := list(); got != plain {
		t.Errorf("with Git\n got %s\nwant %s", got, plain)
	}
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
}

func TestNestedRepository(t *testing.T) {
	x := setup(t)
	git(t, x.Root, "init", "-q")
	write(t, x.Root, "sub/s.go", "package s\n\nfunc SubFn() {}\n")
	write(t, x.Root, "sub/.gitignore", "no.go\n")
	write(t, x.Root, "sub/no.go", "package s\n\nfunc Ignored() {}\n")
	git(t, filepath.Join(x.Root, "sub"), "init", "-q")
	update(t, x, false)
	has(t, ask(t, x, "show", "SubFn"), "sub/s.go")
	has(t, ask(t, x, "show", "Ignored"), "no definition")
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
		end := col + 4
		if sym == check {
			end++
		}
		o := &scip.Occurrence{Range: []int32{line, col, end}, Symbol: sym} //nolint:staticcheck // old indexers write this field
		if line%2 == 1 {                                                   // the new format of a range
			o.Range = nil //nolint:staticcheck // see above
			o.SetSourceRange(scip.Range{Start: scip.Position{Line: line, Character: col}, End: scip.Position{Line: line, Character: end}})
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

// The content of a file shows if SCIP data is right for it. The times do not: `git checkout` and `cp` change them.
func TestSCIPChecksContent(t *testing.T) {
	src := repo["store/store.go"]
	for name, c := range map[string]struct {
		src  string
		age  time.Duration // how much newer the file is than the SCIP data
		want bool          // the file has exact data
	}{
		"same content, newer file": {src, time.Hour, true},
		"moved lines, newer file":  {"\n" + src, time.Hour, false},
		"moved lines, older file":  {"\n" + src, -time.Hour, false},
		"cut file, older file":     {src[:strings.Index(src, "\treturn")], -time.Hour, false},
		"new code at the end":      {src + "\nfunc more() { check(\"\") }\n", -time.Hour, false},
	} {
		t.Run(name, func(t *testing.T) {
			x := setup(t)
			write(t, x.Root, "store/store.go", c.src)
			p := scipFile(t, x)
			at := time.Now().Add(c.age)
			if err := os.Chtimes(filepath.Join(x.Root, "store/store.go"), at, at); err != nil {
				t.Fatal(err)
			}
			update(t, x, false)
			if err := x.ImportSCIP(t.Context(), p); err != nil {
				t.Fatal(err)
			}
			var exact bool
			if err := x.db.QueryRow("SELECT scip FROM file WHERE path='store/store.go'").Scan(&exact); err != nil || exact != c.want {
				t.Errorf("exact data %v (%v)", exact, err)
			}
		})
	}
}

func TestSCIPChecksIndexedVersion(t *testing.T) {
	x := setup(t)
	write(t, x.Root, "store/store.go", strings.Replace(repo["store/store.go"], "disk", "tape", 1)) // not in the index
	if err := x.ImportSCIP(t.Context(), scipFile(t, x)); err != nil {
		t.Fatal(err)
	}
	var exact int
	if err := x.db.QueryRow("SELECT sum(scip) FROM file WHERE path='store/store.go'").Scan(&exact); err != nil || exact != 0 {
		t.Errorf("exact data for a version that is not in the index: %d (%v)", exact, err)
	}
}

func TestFits(t *testing.T) {
	const src = "a := größe + size(45.0_r)\n  end"
	for _, c := range []struct {
		name       string
		line, a, b int32
		sym        string
		want       bool
	}{
		{"a word", 0, 0, 1, "p a.", true},
		{"start of a word", 1, 2, 4, "p en.", false},
		{"end of a word", 1, 3, 5, "p nd.", false},
		{"space", 1, 1, 5, "p end.", false},
		{"behind the end of the line", 1, 2, 9, "p end.", false},
		{"behind the end of the file", 9, 0, 1, "p a.", false},
		{"not a range", 0, 4, 1, "p a.", false},
		{"no text, as for a module", 0, 0, 0, "p m/", true},
		{"columns are unclear after non-ASCII text", 0, 12, 14, "p size().", true},
		{"a local symbol", 1, 3, 5, "local 1", true},
		{"no symbol", 1, 3, 5, "", true},
	} {
		o := &scip.Occurrence{Symbol: c.sym}
		o.SetSourceRange(scip.Range{Start: scip.Position{Line: c.line, Character: c.a}, End: scip.Position{Line: c.line, Character: c.b}})
		if got := fits([]byte(src), &scip.Document{Occurrences: []*scip.Occurrence{o}}); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
	// C++ puts a literal operator directly behind the number.
	o := &scip.Occurrence{Symbol: "cxx . . $ `operator\"\"_r`(1).", Range: []int32{0, 4, 6}} //nolint:staticcheck // old indexers write this field
	if !fits([]byte("45.0_r"), &scip.Document{Occurrences: []*scip.Occurrence{o}}) {
		t.Error("literal operator")
	}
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
	if d, text, err := x.Source(ctx, ns[0].ID, "", ""); err != nil || d.Line != 8 || !strings.HasPrefix(text, "func check") {
		t.Errorf("source: %+v %q %v", d, text, err)
	}
	if _, _, err := x.Source(ctx, 999, "", ""); err == nil {
		t.Error("no error for a wrong id")
	}
}

func TestGitIgnoreAndRoot(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	x := setup(t)
	git(t, x.Root, "init", "-q")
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

func TestHonestAnswers(t *testing.T) {
	x := setup(t)
	write(t, x.Root, "c/c.go", "package c\n\ntype A struct{}\ntype B struct{}\n\nfunc (A) Close() {}\nfunc (B) Close() {}\nfunc open() {}\n\nfunc use(a A) { a.Close(); once() }\nfunc once() {}\n\nvar check = 1\n")
	write(t, x.Root, "d/tool.py", "x = 1\n")
	update(t, x, true)
	const warn = "definitions have the name"
	has(t, ask(t, x, "refs", "A.Close"), "! 2 definitions have the name Close; the type is not checked. Exact: shrews scip")
	hasNot(t, ask(t, x, "refs", "once"), warn)

	has(t, ask(t, x, "show", "open"), "also: Open ", "\nc/c.go:8 function open")
	has(t, ask(t, x, "show", "store.go:open"), "also: Open store/store.go", "no definition of store.go:open")
	hasNot(t, ask(t, x, "show", "once"), "also:")
	hasNot(t, ask(t, x, "show", "Check"), "also: check c/c.go") // a variable says nothing
	if got := otherCase("a.éb"); got != "a.Éb" {
		t.Error(got)
	}

	has(t, ask(t, x, "show", "store.go"), "store/store.go\n  4-6 func Open")
	has(t, ask(t, x, "show", "tool.py"), "several files have this name:\n  d/tool.py\n  py/tool.py\n")
	has(t, ask(t, x, "show", "ore.go"), "no definition of ore.go")
	for i := range 11 {
		write(t, x.Root, fmt.Sprintf("many/%d/same.go", i), "package same\n")
	}
	write(t, x.Root, "empty/none.go", "")
	update(t, x, true)
	if got := ask(t, x, "show", "same.go"); strings.Count(got, "same.go") != 10 || !strings.HasSuffix(got, "  ...\n") {
		t.Error(got)
	}
	has(t, ask(t, x, "show", "none.go"), "no definition of none.go")

	has(t, ask(t, x, "s", "Open("), "literal", "store/store.go")
	has(t, ask(t, x, "s", `Open\(`), "store/store.go")
}
