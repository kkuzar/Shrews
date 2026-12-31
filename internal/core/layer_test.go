package core

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// worktree adds a Git worktree of r on a new branch, and opens it.
func (r gitRepo) worktree(name string) gitRepo {
	r.t.Helper()
	root := filepath.Join(filepath.Dir(r.Root), filepath.Base(r.Root)+"-"+name)
	r.t.Cleanup(func() { _ = os.RemoveAll(root) })
	r.do("worktree", "add", "-q", "-b", name, root)
	root, err := FindRoot(root)
	if err != nil {
		r.t.Fatal(err)
	}
	x, err := Open(root)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = x.Close() })
	return gitRepo{x, r.t}
}

func TestAllBranches(t *testing.T) {
	r := gitSetup(t)
	for _, b := range []string{"done", "one", "two"} {
		r.do("checkout", "-qb", b, "main")
		r.commit(map[string]string{b + ".go": "package main\n\nfunc On" + b + "() {}\n"})
	}
	r.do("checkout", "-q", "main")
	r.do("merge", "-q", "done")
	if got := r.names(); got != "" {
		t.Errorf("without the option: %s", got)
	}
	if err := r.SetBranches(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if got := r.names(); got != "one two" && got != "two one" {
		t.Errorf("on main: %s", got)
	}
	r.do("checkout", "-q", "one")
	if got := r.names(); got != "main two" {
		t.Errorf("on a branch: %s", got)
	}
	r.do("checkout", "-q", "main")
	if err := r.SetBranches(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if got := r.names(); got != "" {
		t.Errorf("after the end of the option: %s", got)
	}
	if err := setup(t).SetBranches(t.Context(), true); err == nil {
		t.Error("a folder without Git gives no error")
	}
}

func TestWorktree(t *testing.T) {
	r := gitSetup(t)
	r.commit(map[string]string{"old.go": "package main\n\n// Kettle boils water.\nfunc Kettle() { shared() }\n", "same.go": "package main\n\nfunc shared() {}\n"})
	update(t, r.Index, true)
	if err := r.SetBranches(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	w := r.worktree("work")
	if w.Main() != r.Root {
		t.Fatalf("main folder %q, want %q", w.Main(), r.Root)
	}
	w.commit(map[string]string{"new.go": "package main\n\nfunc Teapot() { shared() }\n", "py/tool.py": ""})
	write(t, w.Root, "old.go", "package main\n\n// Pan fries eggs.\nfunc Pan() { shared() }\n") // not committed
	write(t, w.Root, "draft.go", "package main\n\nfunc Draft() { Teapot() }\n")                 // not in Git
	write(t, r.Root, "main.txt", "only in the main folder, not in Git")
	write(t, r.Root, "store/store.go", strings.Replace(repo["store/store.go"], "Open(p string)", "Open(p string, n int)", 1))

	st := update(t, w.Index, false)
	if want := len(must(w.files(t.Context(), ""))(t)); st.Files != want {
		t.Errorf("%d files, the index has %d", st.Files, want)
	}
	if fileExists(filepath.Join(w.Root, dirName)) {
		t.Error("the worktree has an index folder")
	}
	has(t, ask(t, w.Index, "show", "Kettle", "Pan", "Draft"), "no definition of Kettle", "old.go:4 function Pan", "func Pan() { shared() }", "draft.go:3")
	hasNot(t, ask(t, w.Index, "show", "Open"), "n int")
	has(t, ask(t, w.Index, "refs", "shared"), "2 uses in 2 files", "in Pan\n    4 func Pan() { shared() }", "in Teapot")
	has(t, ask(t, w.Index, "calls", "shared"), "called by 2\n", "new.go:3 Teapot [syntax]", "old.go:4 Pan [syntax]")
	has(t, ask(t, w.Index, "calls", "Teapot"), "calls 1\n  same.go:3 shared", "called by 1\n  draft.go:3 Draft")
	has(t, ask(t, w.Index, "find", "fries eggs"), "old.go:4")
	has(t, ask(t, w.Index, "find", "boils water"), "no match")
	has(t, ask(t, w.Index, "s", "shared"), "new.go", "old.go", "same.go")
	has(t, ask(t, w.Index, "s", "Kettle"), "no match")
	has(t, ask(t, w.Index, "s", "only in the main folder"), "no match")
	has(t, ask(t, w.Index, "show", "Kettle", "-in", "main"), "old.go:4")
	has(t, ask(t, w.Index, "merge", "main"), "merge main into the current branch")
	has(t, must(w.Status(t.Context()))(t), "a part of the index in "+r.Root, "with 4 files of its own") // store.go too: it differs in main
	for _, level := range []string{"dir", "file", "symbol"} {
		g := must(w.Graph(t.Context(), level, "", 1, 300))(t)
		if s := jsonList([]any{g}); level != "dir" && (!strings.Contains(s, "draft.go") || strings.Contains(s, "tool.py")) || g.Old {
			t.Errorf("graph %s: %s", level, s)
		}
	}
	has(t, ask(t, r.Index, "show", "Kettle"), "old.go:4") // the main folder does not change
	has(t, ask(t, r.Index, "show", "Pan"), "no definition")

	// Both folders change, and each question sees it.
	write(t, r.Root, "same.go", "package main\n\nfunc shared() {}\n\nfunc InMain() {}\n")
	write(t, w.Root, "old.go", "package main\n\nfunc Wok() {}\n")
	if err := os.Remove(filepath.Join(w.Root, "draft.go")); err != nil {
		t.Fatal(err)
	}
	update(t, w.Index, false)
	has(t, ask(t, w.Index, "show", "InMain", "Wok", "Draft", "Pan"), "no definition of InMain", "old.go:3", "no definition of Draft", "no definition of Pan")
	if g := must(w.Graph(t.Context(), "file", "", 1, 300))(t); strings.Contains(jsonList([]any{g}), "draft.go") {
		t.Error("the graph is old")
	}
	if err := os.Remove(filepath.Join(w.Root, "old.go")); err != nil {
		t.Fatal(err)
	}
	w.do("checkout", "-q", "--", ".")
	update(t, w.Index, false)
	has(t, ask(t, w.Index, "show", "Kettle"), "old.go:4") // as in the commit again

	for _, err := range []error{w.SetScope(t.Context(), Scope{}), w.RunIndexers(t.Context()), w.ImportSCIP(t.Context(), "x"), w.SetBranches(t.Context(), true)} {
		if err == nil || !strings.Contains(err.Error(), "shrews -C "+r.Root) {
			t.Error(err)
		}
	}
	if got := w.Branches(t.Context()); got != nil {
		t.Error(got)
	}

	// The part of a worktree stays until the worktree is gone.
	part := w.dir
	r.names2(t)
	if !fileExists(part) {
		t.Error("the part of the worktree is gone")
	}
	_ = w.Close()
	r.do("worktree", "remove", "--force", w.Root)
	r.names2(t)
	if fileExists(part) {
		t.Error("the part of a deleted worktree stays")
	}
}

func (r gitRepo) names2(t *testing.T) {
	t.Helper()
	update(t, r.Index, true)
	r.Branches(t.Context())
}

func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

// Without the option, or with an index of its own, a worktree is a repository like all others.
func TestWorktreeAlone(t *testing.T) {
	r := gitSetup(t)
	update(t, r.Index, true)
	w := r.worktree("alone")
	var log strings.Builder
	w.Log = func(f string, a ...any) { log.WriteString(strings.TrimSpace(f)); log.WriteString(jsonList(a)) }
	update(t, w.Index, false)
	if w.Main() != "" || !fileExists(filepath.Join(w.Root, dirName, "index.db")) || !strings.Contains(log.String(), "index -branches") {
		t.Error(w.Main(), log.String())
	}
	log.Reset()
	r.Log = func(f string, a ...any) { log.WriteString(f) }
	if err := r.SetBranches(t.Context(), true); err != nil || !strings.Contains(log.String(), "clean") {
		t.Error(err, log.String())
	}
	x := must(Open(w.Root))(t)
	if x.Main() != "" {
		t.Error("the index of the worktree is not in use")
	}
	_ = x.Close()

	// A worktree in the main folder is not a part of it.
	r.do("worktree", "add", "-q", "-b", "inside", filepath.Join(r.Root, "wt"))
	update(t, r.Index, true)
	hasNot(t, ask(t, r.Index, "show", "Open"), "wt/")
}

// Compiler data of the main folder stays exact for the files that do not differ.
func TestWorktreeExact(t *testing.T) {
	r := gitSetup(t)
	if err := firstErr(r.ImportSCIP(t.Context(), scipFile(t, r.Index)), os.Remove(filepath.Join(r.Root, "index.scip")), r.SetBranches(t.Context(), true)); err != nil {
		t.Fatal(err)
	}
	w := r.worktree("exact")
	update(t, w.Index, false)
	has(t, ask(t, w.Index, "calls", "store.go:Open"), "check [exact]", "main.go:5 main [exact]")
	write(t, w.Root, "store/store.go", "package store\n\n\n\n\n\n\n"+strings.TrimPrefix(repo["store/store.go"], "package store\n")) // the definition moves
	update(t, w.Index, false)
	has(t, ask(t, w.Index, "calls", "store.go:Open"), "check [syntax]", "main.go:5 main [exact]")
	has(t, ask(t, r.Index, "calls", "store.go:Open"), "check [exact]")
	write(t, w.Root, "main.go", "package main\n\nfunc main() { store.Open(1) }\n")
	update(t, w.Index, false)
	has(t, ask(t, w.Index, "calls", "store.go:Open"), "main.go:3 main [syntax]")
}

func TestWorktreeLimits(t *testing.T) {
	r := gitSetup(t)
	files := map[string]string{}
	for i := range 700 {
		files["many/f"+string(rune('a'+i%26))+strings.Repeat("x", i/26)+".go"] = "package many\n\nfunc PaymentRefund() {}\n"
	}
	r.commit(files)
	update(t, r.Index, true)
	if err := r.SetBranches(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	w := r.worktree("many")
	for p := range files {
		files[p] = "package many\n\nfunc CustomerInvoice() {}\n"
	}
	delete(files, "many/fa.go")
	w.commit(files) // more than maxOverlay: text shards of its own
	update(t, w.Index, false)
	has(t, ask(t, w.Index, "find", "payment refund"), "many/fa.go:3")
	has(t, ask(t, w.Index, "find", "customer invoice", "-n", "2"), "many/f")
	has(t, ask(t, w.Index, "s", "PaymentRefund"), "many/fa.go")
	hasNot(t, ask(t, w.Index, "s", "PaymentRefund"), "many/fb.go")
	has(t, ask(t, w.Index, "s", "CustomerInvoice", "-n", "1"), "(1 of 699 shown")
}

// The views must not read a full table for one name.
func TestLayerPlans(t *testing.T) {
	r := gitSetup(t)
	r.do("checkout", "-qb", "work")
	r.commit(map[string]string{"main.go": "package main\n"})
	update(t, r.Index, true)
	s := must(r.On(t.Context(), "main"))(t)
	defer s.Close()
	for _, q := range []string{
		"SELECT " + defCols + "WHERE d.name='x' AND (''='' OR f.path LIKE 'x')",
		"SELECT " + defCols + "WHERE d.id" + strings.Replace(inList, "?", "'[1]'", 1),
		"SELECT " + defCols + "WHERE f.path='x'",
		"SELECT s.id, coalesce((SELECT id FROM file WHERE path=s.path),0) FROM sym s WHERE s.name='x'",
		"SELECT o.sym, coalesce((SELECT name FROM def WHERE id=o.def),'') FROM sym s JOIN occ o ON o.sym=s.id JOIN file f ON f.id=o.file WHERE s.name='x'",
		"SELECT f.id FROM json_each('[]') r JOIN file f ON f.id=r.value->>0",
	} {
		rows := must(s.db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+q))(t)
		for rows.Next() {
			var a, b, c int
			var line string
			if err := rows.Scan(&a, &b, &c, &line); err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(line, "SCAN") && !strings.Contains(line, "VIRTUAL") && !strings.Contains(line, "CONSTANT") || strings.HasPrefix(line, "MATERIALIZE") || strings.Contains(line, "AUTOMATIC") {
				t.Errorf("%s\n  %s", q, line)
			}
		}
		_ = rows.Close()
	}
}

// A repository can hold a link with the name of the index folder. Shrews must not write through it.
func TestIndexLinks(t *testing.T) {
	for _, at := range []string{dirName, dirName + "/index.db", dirName + "/.gitignore"} {
		r := gitRepo{&Index{Root: t.TempDir()}, t}
		out := filepath.Join(t.TempDir(), "out")
		link := filepath.Join(r.Root, at)
		if err := firstErr(os.MkdirAll(filepath.Dir(link), 0o755), os.Symlink(out, link)); err != nil {
			t.Skip(err)
		}
		r.do("init", "-q")
		r.do("add", "-f", at)
		if x, err := Open(r.Root); err == nil {
			_ = x.Close()
			t.Errorf("%s: no error", at)
		}
		if _, err := os.Lstat(out); err == nil {
			t.Errorf("%s: Shrews wrote through the link", at)
		}
	}
}

// Git has more ways to hide a change than an ordinary edit.
func TestWorktreeHidden(t *testing.T) {
	r := gitSetup(t)
	r.commit(map[string]string{"b.go": "package main\n\nfunc Beta() {}\n", "c.go": "package main\n\nfunc Gamm() {}\n"})
	update(t, r.Index, true)
	if err := r.SetBranches(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	w := r.worktree("w")
	write(t, w.Root, "c.go", "package main\n\nfunc Gimm() {}\n") // the same size in the same second as the checkout
	time.Sleep(1100 * time.Millisecond)
	update(t, w.Index, false)
	has(t, ask(t, w.Index, "show", "Gimm", "Gamm"), "c.go:3 function Gimm", "no definition of Gamm")

	r.do("update-index", "--skip-worktree", "b.go")
	write(t, r.Root, "b.go", "package main\n\nfunc BetaMain() {}\n")
	update(t, w.Index, false)
	has(t, ask(t, w.Index, "show", "Beta", "BetaMain"), "b.go:3 function Beta\n", "no definition of BetaMain")
	update(t, r.Index, false)
	has(t, ask(t, r.Index, "show", "Beta", "BetaMain", "-in", "w"), "b.go:3 function Beta\n", "no definition of BetaMain")
	w.do("update-index", "--assume-unchanged", "b.go")
	write(t, w.Root, "b.go", "package main\n\nfunc BetaTree() {}\n")
	update(t, w.Index, false)
	has(t, ask(t, w.Index, "show", "BetaTree"), "b.go:3")

	write(t, r.Root, "large-main.txt", strings.Repeat("x", 3<<20))
	write(t, w.Root, "large-tree.txt", strings.Repeat("x", 3<<20))
	if fs, _, err := w.TooLarge(t.Context()); err != nil || len(fs) != 1 || !strings.HasPrefix(fs[0], "large-tree") {
		t.Error(fs, err)
	}
	if g := must(must(r.On(t.Context(), "w"))(t).Graph(t.Context(), "symbol", "", 1, 10))(t); g.Root != filepath.Base(r.Root) {
		t.Errorf("the graph has the name %s", g.Root)
	}
	if err := w.Bench(t.Context(), io.Discard, time.Millisecond); err != nil {
		t.Error(err)
	}
	inside := filepath.Join(w.Root, "inside")
	r.do("worktree", "add", "-q", "-b", "inside", inside)
	update(t, w.Index, false)
	hasNot(t, ask(t, w.Index, "refs", "Open"), "inside/")

	// The main folder on a new branch, and a worktree without files.
	r.do("worktree", "add", "-q", "--no-checkout", "-b", "empty", r.Root+"-empty")
	t.Cleanup(func() { _ = os.RemoveAll(r.Root + "-empty") })
	x := must(Open(must(FindRoot(r.Root + "-empty"))(t)))(t)
	defer x.Close()
	if st := update(t, x, false); st.Files != 0 {
		t.Error(st)
	}
	r.do("update-index", "--no-skip-worktree", "b.go")
	r.do("checkout", "-q", "--", "b.go")
	r.do("switch", "-q", "--orphan", "pages")
	update(t, w.Index, false)
	has(t, ask(t, w.Index, "show", "BetaTree", "Open"), "b.go:3", "func Open")

	if err := r.SetBranches(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	r.Branches(t.Context())
	if fileExists(w.dir) {
		t.Error("the part of the worktree stays without the option")
	}
}

// An update of the main folder between the comparison and the question must not change the answer.
func TestWorktreeSteady(t *testing.T) {
	r := gitSetup(t)
	r.commit(map[string]string{"b.go": "package main\n\nfunc Beta() {}\n"})
	update(t, r.Index, true)
	if err := r.SetBranches(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	w := r.worktree("w")
	update(t, w.Index, false)
	write(t, r.Root, "b.go", "package main\n\n\n\nfunc Other() {}\n")
	has(t, ask(t, w.Index, "show", "Beta"), "func Beta() {}") // not in the index yet, but the lines are new
	write(t, r.Root, "b.go", "package main\n\nfunc Third() {}\n")
	has(t, ask(t, w.Index, "calls", "Beta"), "called by 0")
	update(t, w.Index, false)
	write(t, r.Root, "b.go", "package main\n\nfunc Beta() {}\n")
	update(t, w.Index, false)
	write(t, r.Root, "b.go", "package main\n\nfunc Fourth() {}\n")
	update(t, r.Index, false)
	has(t, ask(t, w.Index, "show", "Beta", "Fourth"), "func Beta() {}", "no definition of Fourth")
}

// A file that changes between the comparison and the update needs a new comparison.
func TestSettle(t *testing.T) {
	x := opened(t)
	n := 0
	gen, err := x.settle(t.Context(), func() error {
		if n++; n < 3 {
			write(t, x.Root, "a.go", "package a\n"+strings.Repeat("\n", n))
		}
		return nil
	})
	if err != nil || n != 3 || gen != x.gen(t.Context()) {
		t.Error(err, n, gen)
	}
}

// Many processes can ask the first question at the same moment.
func TestOpenTogether(t *testing.T) {
	for range 10 {
		root, errs := t.TempDir(), make(chan error)
		for range 8 {
			go func() {
				x, err := Open(root)
				if err == nil {
					err = x.Close()
				}
				errs <- err
			}()
		}
		for range 8 {
			if err := <-errs; err != nil {
				t.Error(err)
			}
		}
	}
}
