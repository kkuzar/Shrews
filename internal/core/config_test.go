package core

import (
	"context"
	"os"
	"strings"
	"testing"
)

func config(t *testing.T, x *Index) string {
	t.Helper()
	b, err := os.ReadFile(x.path(LocalConfig))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func indexed(t *testing.T, x *Index) string {
	t.Helper()
	fs, err := x.files(context.Background(), "ORDER BY path")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range fs {
		names = append(names, f.path)
	}
	return strings.Join(names, " ")
}

func TestDefaultConfig(t *testing.T) {
	for _, repo := range []bool{false, true} {
		x := empty(t)
		for _, n := range []string{"a.go", ".github/workflows/ci.yml", ".vscode/s.json", "sub/.idea/x.xml", "graphify-out/cache/1.json", "graphify-out/cache/2.json", "TAGS", ".gitignore", "._a.go"} {
			write(t, x.Root, n, "text")
		}
		if repo {
			git(t, x.Root, "init", "-q")
		}
		y, err := Open(x.Root)
		if err != nil {
			t.Fatal(err)
		}
		defer y.Close()
		st := update(t, y, true)
		if got, want := indexed(t, y), ".github/workflows/ci.yml .gitignore a.go"; got != want {
			t.Errorf("git %v: %s, want %s", repo, got, want)
		}
		has(t, st.Ignored, "graphify-out/", ".vscode/", "sub/.idea/", "TAGS")
		if repo {
			has(t, st.Ignored, "graphify-out/ (2 files)")
		}
		hasNot(t, st.Ignored, "._a.go", dirName+"/")
		if err := y.SetScope(context.Background(), Scope{Include: []string{".vscode"}}); err != nil {
			t.Fatal(err)
		}
		update(t, y, true)
		if got := indexed(t, y); got != ".vscode/s.json" {
			t.Errorf("a clear wish: %s", got)
		}
	}
}

func TestSetFolder(t *testing.T) {
	x := setup(t)
	set := func(dir string, in bool, want string) {
		t.Helper()
		if err := x.SetFolder(dir, in); err != nil {
			t.Fatal(err)
		}
		update(t, x, true)
		if got := indexed(t, x); got != want {
			t.Errorf("%s %v: %s, want %s\n%s", dir, in, got, want, config(t, x))
		}
	}
	const all = "README.md blob.bin main.go py/tool.py store/store.go"
	before := config(t, x)
	set("py", false, "README.md blob.bin main.go store/store.go")
	has(t, config(t, x), "- /py/", "# folders that start with a dot", "# Only these folders")
	set("py", true, all)
	hasNot(t, config(t, x), "/py/")
	if strings.Count(config(t, x), "\n") < strings.Count(before, "\n")-2 {
		t.Errorf("the comments are gone:\n%s", config(t, x))
	}
	write(t, x.Root, ".tools/a.go", "package a\n")
	set(".tools", true, ".tools/a.go "+all)
	has(t, config(t, x), `!/.tools/`)
	fs, err := x.Folders()
	if err != nil || len(fs) != 3 || fs[0].Path != ".tools" || fs[0].Out || fs[0].Files != 1 {
		t.Errorf("%+v %v", fs, err)
	}

	for _, empty := range []string{"", "# only a comment\n"} {
		write(t, x.Root, LocalConfig, empty)
		update(t, x, true)
		set("py", false, ".tools/a.go README.md blob.bin main.go store/store.go")
	}
	write(t, x.Root, LocalConfig, "max-size: 1MB\n")
	set("py", false, ".tools/a.go README.md blob.bin main.go store/store.go")
	for _, bad := range []string{"exclud: [a]\n", "max-size: big\n", "exclude: ['[']\n", "exclude: {\n"} {
		write(t, x.Root, LocalConfig, bad)
		if _, err := x.Update(context.Background(), true); err == nil || !strings.Contains(err.Error(), LocalConfig) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestReadSource(t *testing.T) {
	x := empty(t)
	text, zero := strings.Repeat("a", 20000), "\x00"+strings.Repeat("a", 20000)
	for _, c := range []struct {
		content string
		size    int64
		want    int
	}{{text, 20000, 20000}, {text, 5, 20000}, {text, 30000, 20000}, {"abc", 3, 3}, {"", 0, 0}, {zero, 20001, binaryPart}} {
		write(t, x.Root, "f", c.content)
		b, err := readSource(x.path("f"), c.size)
		if err != nil || len(b) != c.want || !strings.HasPrefix(c.content, string(b)) {
			t.Errorf("size %d of %d: %d bytes, %v", c.size, len(c.content), len(b), err)
		}
	}
}

// openEmpty has files but no index of them.
func openEmpty(t *testing.T) *Index {
	t.Helper()
	root := empty(t).Root
	for _, n := range []string{"a.go", "b/b.go"} {
		write(t, root, n, "package main\n")
	}
	x, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = x.Close() })
	return x
}

// An error in the first build leaves no half index and no folder of the text index.
func TestFirstBuildCancel(t *testing.T) {
	x := openEmpty(t)
	ctx, cancel := context.WithCancel(context.Background())
	x.Live = func(s State) {
		if strings.Contains(s.Phase, "parse") {
			cancel()
		}
	}
	if _, err := x.Update(ctx, true); err == nil {
		t.Fatal("no error")
	}
	if left := listDir(x.path(dirName), "zoekt-*"); len(left) > 0 {
		t.Errorf("left: %v", left)
	}
	x.Live = nil
	update(t, x, true)
	if got := indexed(t, x); got != "a.go b/b.go" {
		t.Errorf("after a new build: %s", got)
	}
}

// A name in an include list is stronger than the default rule for folders with a dot.
func TestIncludeDotFolder(t *testing.T) {
	x := openEmpty(t)
	for _, n := range []string{".sb/a.go", "p/.sb/b.go", ".other/c.go", "p/.x/y/d.go"} {
		write(t, x.Root, n, "package main\n")
	}
	for _, c := range []struct{ team, flag, want string }{
		{"include .sb/\n", "", ".sb/a.go p/.sb/b.go"},
		{"", ".sb", ".sb/a.go p/.sb/b.go"},
		{"", "**/.sb", ".sb/a.go p/.sb/b.go"},
		{"", "p/.x/y", "p/.x/y/d.go"},
		{"", "p", ""},
	} {
		write(t, x.Root, ConfigName, c.team)
		var s Scope
		if c.flag != "" {
			s.Include = []string{c.flag}
		}
		if err := x.SetScope(context.Background(), s); err != nil {
			t.Fatal(err)
		}
		update(t, x, true)
		if got := indexed(t, x); got != c.want {
			t.Errorf("%+v: %s", c, got)
		}
	}
	// The own choice of the user is stronger than the team file.
	write(t, x.Root, ConfigName, "include .sb/\n")
	if err := firstErr(x.SetScope(context.Background(), Scope{}), x.SetFolder(".sb", false)); err != nil {
		t.Fatal(err)
	}
	update(t, x, true)
	if got := indexed(t, x); got != "p/.sb/b.go" {
		t.Errorf("own choice: %s", got)
	}
}

func TestPackages(t *testing.T) {
	const old = "exclude: [.*/]\n" // a file from an earlier version
	for _, c := range []struct {
		name, ignore   string
		git, commit    bool
		plain, allowed string
	}{
		{"ignored", "node_modules\n", true, false, ".gitignore a.go", ".gitignore a.go"},
		{"no Git", "", false, false, "a.go", "a.go web/node_modules/p/i.js"},
		{"committed", "", true, true, "a.go", "a.go web/node_modules/p/i.js"},
		{"new", "", true, false, "a.go", "a.go web/node_modules/p/i.js"},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := openEmpty(t)
			if err := os.RemoveAll(x.path("b")); err != nil {
				t.Fatal(err)
			}
			write(t, x.Root, "web/node_modules/p/i.js", "function theirs() {}\n")
			if c.ignore != "" {
				write(t, x.Root, ".gitignore", c.ignore)
			}
			if c.git {
				git(t, x.Root, "init", "-q")
			}
			if c.commit {
				git(t, x.Root, "add", "-A")
			}
			for _, s := range []struct{ conf, want string }{{old, c.plain}, {"exclude: ['!node_modules/']\n", c.allowed}} {
				write(t, x.Root, LocalConfig, s.conf)
				update(t, x, true)
				if got := indexed(t, x); got != s.want {
					t.Errorf("%q: %s, want %s", s.conf, got, s.want)
				}
			}
		})
	}
}

func TestPackagesOnScreen(t *testing.T) {
	x := openEmpty(t)
	write(t, x.Root, "node_modules/p/i.js", "function theirs() {}\n")
	for _, c := range []struct {
		in   bool
		want string
	}{{true, "a.go b/b.go node_modules/p/i.js"}, {false, "a.go b/b.go"}} {
		if err := x.SetFolder("node_modules", c.in); err != nil {
			t.Fatal(err)
		}
		update(t, x, true)
		if got := indexed(t, x); got != c.want {
			t.Errorf("in = %v: %s", c.in, got)
		}
	}
}

func TestAdd(t *testing.T) {
	x := openEmpty(t)
	write(t, x.Root, ".gitignore", "node_modules\n*.log\n")
	for _, n := range []string{"node_modules/.pnpm/react@1/i.js", "node_modules/.pnpm/react@1/node_modules/dep/d.js", "node_modules/.pnpm/react@1/x.log", "node_modules/vue/i.js", "one.log", "two.log"} {
		write(t, x.Root, n, "function theirs() {}\n")
	}
	if err := os.Symlink(".pnpm/react@1", x.path("node_modules/react")); err != nil {
		t.Skip(err)
	}
	write(t, x.Root, "node_modules/vue/.gitignore", "own.js\n")
	write(t, x.Root, "node_modules/vue/own.js", "x\n")
	git(t, x.Root, "init", "-q")
	const own = ".gitignore a.go b/b.go"
	for _, c := range []struct {
		s    Scope
		want string
	}{
		{Scope{Add: []string{"node_modules/vue/"}}, own + " node_modules/vue/.gitignore node_modules/vue/i.js"},
		{Scope{Add: []string{"node_modules/react"}}, own + " node_modules/react/i.js node_modules/react/node_modules/dep/d.js node_modules/react/x.log"}, // a link of pnpm
		{Scope{Add: []string{"node_modules/react"}, Exclude: []string{"dep", "*.log"}}, own + " node_modules/react/i.js"},
		{Scope{Add: []string{"./one.log"}, Include: []string{"b"}}, "b/b.go one.log"},
		{Scope{Add: []string{"b", "a.go"}}, own}, // not two times
		{Scope{}, own},
	} {
		if err := x.SetScope(t.Context(), c.s); err != nil {
			t.Fatal(err)
		}
		for range 2 { // the choice stays
			update(t, x, false)
			if got := indexed(t, x); got != c.want {
				t.Errorf("%+v\n got %s\nwant %s", c.s, got, c.want)
			}
		}
	}
	for _, bad := range []string{".", "..", "../x", "/etc", ".git", "b/.git/x", dirName, "none"} {
		if err := x.SetScope(t.Context(), Scope{Add: []string{bad}}); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
	if err := x.SetScope(t.Context(), Scope{Add: []string{"node_modules/vue"}}); err != nil {
		t.Fatal(err)
	}
	if s, err := x.Status(t.Context()); err != nil {
		t.Error(err)
	} else {
		has(t, s, "left out by default: node_modules/", "added by shrews index -add: node_modules/vue")
	}
	if err := os.RemoveAll(x.path("node_modules")); err != nil {
		t.Fatal(err)
	}
	update(t, x, false)
	if got := indexed(t, x); got != own {
		t.Errorf("after the folder is gone: %s", got)
	}
}
