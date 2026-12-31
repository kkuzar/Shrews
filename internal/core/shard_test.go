package core

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestShardSidecar(t *testing.T) {
	x := setup(t)
	ctx := context.Background()
	name := x.shards(ctx)[0]
	dir := filepath.Dir(name)
	write(t, dir, "._"+filepath.Base(name), "AppleDouble")
	has(t, ask(t, x, "s", "store.Open"), "main.go")
	write(t, dir, "broken.zoekt", "bad")
	if _, _, err := x.Text(ctx, "store.Open"); err == nil {
		t.Fatal("ignored a broken shard")
	} else {
		has(t, err.Error(), "broken.zoekt", "shrews index")
	}
}

func TestTextOrder(t *testing.T) {
	x := setup(t)
	for path, line := range map[string]string{
		"readme.md": "RankMe", "a.pb.go": "func RankMe() {}", "b_test.go": "func RankMe() {}",
		"c.go": "func other() {\n RankMe()\n}", "z.go": "// RankMe is here.\nfunc RankMe() {}",
	} {
		write(t, x.Root, path, "package p\n"+line+"\n")
	}
	update(t, x, false)
	got := ask(t, x, "s", "RankMe")
	has(t, ask(t, x, "s", "RankMe", "-n", "1"), "z.go", "func RankMe()", "definitions 1, code 2, tests 1, generated 1, docs 1")
	if strings.Count(got, "z.go\n") != 1 {
		t.Fatalf("split file group: %s", got)
	}
	tail := got
	for _, path := range []string{"z.go", "c.go", "b_test.go", "a.pb.go", "readme.md"} {
		var ok bool
		if _, tail, ok = strings.Cut(tail, path+"\n"); !ok {
			t.Fatalf("expected %s next in %s", path, got)
		}
	}
}
