package core

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type gitRepo struct {
	*Index
	t *testing.T
}

func (r gitRepo) do(args ...string) string {
	r.t.Helper()
	out, err := exec.Command("git", append([]string{"-C", r.Root}, args...)...).CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// commit changes files. An empty text deletes the file.
func (r gitRepo) commit(files map[string]string) {
	r.t.Helper()
	for p, s := range files {
		if s == "" {
			r.do("rm", "-q", p)
		} else {
			write(r.t, r.Root, p, s)
		}
	}
	r.do("add", "-A")
	r.do("commit", "-qm", "x")
}

// names gives the branches with an index, and checks that no other one is on the disk.
func (r gitRepo) names() string {
	r.t.Helper()
	update(r.t, r.Index, true)
	var out []string
	for _, b := range r.Branches(r.t.Context()) {
		out = append(out, b.Name)
	}
	if n := len(listDir(filepath.Join(r.Root, dirName, branchDir), "*")); n != len(out) {
		r.t.Errorf("%d folders for %v", n, out)
	}
	return strings.Join(out, " ")
}

func gitSetup(t *testing.T) gitRepo {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	for _, who := range []string{"AUTHOR", "COMMITTER"} {
		t.Setenv("GIT_"+who+"_NAME", "t")
		t.Setenv("GIT_"+who+"_EMAIL", "t@example.com")
	}
	r := gitRepo{setup(t), t}
	r.do("init", "-q", "-b", "main")
	r.commit(nil)
	return r
}

func TestBranches(t *testing.T) {
	r := gitSetup(t)
	var log []string
	r.Log = func(f string, a ...any) {
		if strings.HasPrefix(f, "branch ") {
			log = append(log, f)
		}
	}
	if got := r.names(); got != "" {
		t.Errorf("on main: %s", got)
	}
	r.do("checkout", "-qb", "base")
	r.commit(map[string]string{"base.go": "package main\n\nfunc OnBase() {}\n"})
	if got := r.names(); got != "main" {
		t.Errorf("a branch of main: %s", got)
	}
	r.do("checkout", "-qb", "top")
	r.commit(map[string]string{"top.go": "package main\n\nfunc OnTop() { OnBase() }\n"})
	if got := r.names(); got != "base main" {
		t.Errorf("a branch of a branch: %s", got)
	}
	r.do("checkout", "-qb", "other", "main")
	r.commit(map[string]string{"o.go": "package main\n"})
	r.do("checkout", "-q", "top")
	if got := r.names(); got != "base main" { // `other` lacks more commits
		t.Errorf("with one more branch: %s", got)
	}
	r.do("config", "branch.top.gh-merge-base", "other")
	if got := r.names(); got != "other main" {
		t.Errorf("with a setting: %s", got)
	}
	r.do("checkout", "-q", "--detach")
	if got := r.names(); got != "main" {
		t.Errorf("without a branch: %s", got)
	}
	r.do("checkout", "-q", "main")
	if got := r.names(); got != "" {
		t.Errorf("back on main: %s", got)
	}
	if len(log) > 0 {
		t.Error(log)
	}
}

func TestOtherBranch(t *testing.T) {
	r := gitSetup(t)
	r.commit(map[string]string{"old.go": "package main\n\n// Kettle boils water.\nfunc Kettle() { shared() }\n", "same.go": "package main\n\nfunc shared() {}\n", "dir": "a file\n"})
	r.do("checkout", "-qb", "work")
	r.commit(map[string]string{"old.go": "", "dir": ""})
	r.commit(map[string]string{"dir/new.go": "package main\n\nfunc Teapot() { shared() }\n",
		"store/store.go": strings.Replace(repo["store/store.go"], "Open(p string)", "Open(p string, n int)", 1)})
	write(t, r.Root, "draft.go", "package main\n\nfunc Draft() { shared() }\n") // not in Git
	update(t, r.Index, true)

	has(t, ask(t, r.Index, "show", "Open", "-in", "main"), "func Open(p string) error {", "def Open")
	hasNot(t, ask(t, r.Index, "show", "Open", "-in", "main"), "n int")
	has(t, ask(t, r.Index, "show", "Open"), "n int")
	has(t, ask(t, r.Index, "show", "old.go", "-in", "main"), "func Kettle()")
	has(t, ask(t, r.Index, "show", "x/old.go", "-in", "main"), "no definition")
	has(t, ask(t, r.Index, "show", "tool.py", "-in", "main"), "py/tool.py\n")
	for _, name := range []string{"shared", "same.go:3"} {
		got := ask(t, r.Index, "refs", name, "-in", "main")
		has(t, got, "def same.go:3", "1 uses in 1 files", "old.go\n  in Kettle\n    4 func Kettle() { shared() }")
		hasNot(t, got, "Teapot", "Draft")
	}
	has(t, ask(t, r.Index, "refs", "shared"), "2 uses in 2 files")
	has(t, ask(t, r.Index, "find", "boils water", "-in", "main"), "old.go:4")
	has(t, ask(t, r.Index, "find", "teapot"), "dir/new.go")
	has(t, ask(t, r.Index, "find", "teapot", "-in", "main"), "no match")
	has(t, ask(t, r.Index, "find", "open", "-n", "1", "-in", "main"), "store/store.go")
	has(t, ask(t, r.Index, "s", "shared", "-in", "main"), "old.go", "same.go")
	hasNot(t, ask(t, r.Index, "s", "shared", "-in", "main"), "new.go", "draft.go")

	// The other branch moves on, and a file becomes a folder: only the difference changes.
	r.do("stash", "-qu")
	r.do("checkout", "-q", "main")
	r.commit(map[string]string{"dir": "", "old.go": "package main\n\nfunc Boiler() {}\n"})
	r.commit(map[string]string{"dir/x.go": "package main\n\nfunc Deep() {}\n"})
	r.do("checkout", "-q", "work")
	update(t, r.Index, false)
	has(t, ask(t, r.Index, "show", "Boiler", "Deep", "Kettle", "-in", "main"), "old.go:3", "dir/x.go:3", "no definition of Kettle")

	for _, bad := range [][]string{{"show", "Open", "-in", "none"}, {"show", "Open", "-in", "--output=x"}, {"calls", "Open", "-in", "main"}, {"merge", "none"}, {"merge", "a", "b"}} {
		if err := r.Run(t.Context(), io.Discard, bad); err == nil {
			t.Errorf("%v: no error", bad)
		}
	}
	if _, err := r.side(t.Context(), "main", 1); err == nil || !strings.Contains(err.Error(), "files differ") {
		t.Error(err)
	}
	if err := setup(t).Run(t.Context(), io.Discard, []string{"show", "Open", "-in", "main"}); err == nil {
		t.Error("a folder without Git gives no error")
	}
}

// The rules of the index are also valid for the other branch.
func TestOtherBranchScope(t *testing.T) {
	r := gitSetup(t)
	r.commit(map[string]string{"gen/a.go": "package gen\n\nfunc Made() {}\n", "a/b.go": "package a\n\nfunc Hand() {}\n", "large.go": "package main\n\nfunc Large() {}\n//" + strings.Repeat("x", 3<<20),
		".shrewsrc": "exclude gen/\n", ".gitignore": "a/\n"})
	r.do("add", "-f", "a/b.go")
	r.do("commit", "-qm", "x")
	r.do("checkout", "-qb", "work")
	r.commit(map[string]string{"gen/a.go": "package gen\n", "a/b.go": "package a\n", "large.go": "package main\n"})
	update(t, r.Index, true)
	got := ask(t, r.Index, "show", "Made", "Hand", "Large", "-in", "main")
	has(t, got, "no definition of Made", "a/b.go:3 func", "no definition of Large")
}

func TestMerge(t *testing.T) {
	r := gitSetup(t)
	r.commit(map[string]string{
		"lib.go": "package main\n\ntype Box struct{ n int }\n\nfunc (b Box) Size() int { return b.n }\n\nfunc Price(n int) int { return n }\n\nfunc Gone() {}\n\nfunc Calm() {}\n",
		"api.go": "package main\n\nfunc Send(s string) {}\n",
	})
	r.do("checkout", "-qb", "work")
	r.commit(map[string]string{
		"api.go": "package main\n\nfunc Send(s string, n int) {}\n",
		"lib.go": "package main\n\ntype Box struct{ n int }\n\nfunc (b Box) Size() int { return b.n + 1 }\n\nfunc Price(n int) int { return n }\n\nfunc Gone() {}\n\nfunc Calm() {}\n",
	})
	r.do("checkout", "-q", "main")
	r.commit(map[string]string{
		"lib.go":  "package main\n\ntype Box struct{ n int }\n\nfunc (b Box) Size() int { return b.n + 2 }\n\nfunc Price(n, m int) int { return n * m }\n\nfunc Calm() { println() }\n",
		"mail.go": "package main\n\nfunc Mail() { Send(\"x\") }\n",
	})
	r.do("checkout", "-q", "work")
	write(t, r.Root, "draft.go", "package main\n\nfunc Draft() { Price(1); Gone(); Calm() }\n")
	update(t, r.Index, true)
	before := r.do("count-objects")
	got := ask(t, r.Index, "merge")
	has(t, got, "merge main into the current branch: 1 commits, 2 files changed there, 3 here",
		"files with a text conflict: 1", "\n  lib.go\n",
		"changed on both sides: 1\n  lib.go:5 Box.Size | there: body changed\n",
		"changed there, used in files that you changed [syntax]: 2\n", "lib.go Gone: removed\n    used at draft.go:3",
		"lib.go:7 Price: func Price(n int) int -> func Price(n, m int) int\n    used at draft.go:3",
		"changed here, used in files that they changed [syntax]: 1\n", "api.go:3 Send: func Send(s string) -> func Send(s string, n int)\n    used at mail.go:3")
	hasNot(t, got, "Calm", " Box ")
	if after := r.do("count-objects"); after != before {
		t.Errorf("the merge check wrote to the repository: %s, before %s", after, before)
	}
	if got := ask(t, r.Index, "merge", "main", "-n", "1"); !strings.Contains(got, "(1 of 2 shown") {
		t.Error(got)
	}
	r.do("checkout", "-q", "main")
	has(t, ask(t, r.Index, "merge"), "nothing to merge")
	r.do("branch", "-q", "behind", "HEAD~1")
	has(t, ask(t, r.Index, "merge", "behind"), "it has nothing new")
	r.do("checkout", "-q", "--orphan", "alone")
	r.commit(nil)
	if err := r.Run(t.Context(), io.Discard, []string{"merge", "main"}); err == nil {
		t.Error("two histories without a common commit give no error")
	}
}

// Files that git cannot give start the branch from zero the next time.
func TestLostObject(t *testing.T) {
	r := gitSetup(t)
	r.do("checkout", "-qb", "work")
	r.commit(map[string]string{"main.go": "package main\n"})
	id := strings.TrimSpace(r.do("rev-parse", "main:main.go"))
	p := filepath.Join(r.Root, ".git", "objects", id[:2], id[2:])
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	r.Log = func(f string, a ...any) { log.WriteString(f) }
	if got := r.Branches(t.Context()); len(got) > 0 || log.Len() == 0 {
		t.Error(got, log.String())
	}
	if err := os.WriteFile(p, b, 0o444); err != nil {
		t.Fatal(err)
	}
	has(t, ask(t, r.Index, "show", "main.go:main", "-in", "main"), "store.Open")
}
