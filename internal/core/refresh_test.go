package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestResumeFirstIndex(t *testing.T) {
	x := opened(t)
	for i := range 5 {
		write(t, x.Root, fmt.Sprintf("%d.go", i), fmt.Sprintf("package p\nfunc Kettle%d() {}\n", i))
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	l, err := x.list(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pr := x.startProgress(true)
	x.Log = func(f string, a ...any) {
		if strings.Contains(f, "checkpoint") {
			cancel()
		}
	}
	_, err = x.applyBatches(ctx, pr, nil, change{todo: l.files}, 2)
	pr.stop(err)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted build: %v", err)
	}
	write(t, x.Root, "0.go", "package p\nfunc Changed() {}\n")
	if st := update(t, x, true); st.Updated != 4 {
		t.Fatalf("expected one reused file, one edit and three remaining files: %+v", st)
	}
	has(t, ask(t, x, "find", "Kettle1"), "1.go")
	has(t, ask(t, x, "show", "Changed", "Kettle4"), "Changed()", "Kettle4()")
	hasNot(t, ask(t, x, "s", "Kettle"), "Kettle0")
}

func TestScopedRefresh(t *testing.T) {
	g := gitSetup(t)
	g.commit(map[string]string{"src/a.go": "package a\nfunc Before() {}", "other/b.go": "package b\nfunc Before() {}"})
	check := func(word, want string) {
		t.Helper()
		args := []string{"s", word, "file:^src/"}
		q, err := g.Prepare(t.Context(), args)
		if err != nil {
			t.Fatal(err)
		}
		if q == g.Index {
			t.Fatal("used full refresh")
		}
		got := ask(t, q, args...)
		has(t, got, want)
		hasNot(t, got, "other/b.go", "ignored.go")
	}
	check("Before", "src/a.go")
	g.do("checkout", "-qb", "next")
	g.commit(map[string]string{"src/a.go": "package a\nfunc After() {}"})
	check("After", "src/a.go")
	g.do("checkout", "-q", "main")
	check("After", "no match")
	write(t, g.Root, "src/.gitignore", "ignored.go\n")
	write(t, g.Root, "src/ignored.go", "Before")
	if err := os.Rename(g.path("src/a.go"), g.path("src/new.go")); err != nil {
		t.Fatal(err)
	}
	check("Before", "src/new.go")
	if err := os.Remove(g.path("src/new.go")); err != nil {
		t.Fatal(err)
	}
	check("Before", "no match")
	q, err := g.Prepare(t.Context(), []string{"s", "Before", "file:^src/", "or", "Before"})
	if err != nil || q != g.Index {
		t.Fatalf("unsafe scope for disjunction: %v", err)
	}
	has(t, ask(t, g.Index, "s", "Before"), "other/b.go")
}
