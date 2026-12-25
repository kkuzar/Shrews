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
