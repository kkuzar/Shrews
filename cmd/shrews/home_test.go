package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"

	"github.com/kkuzar/Shrews/internal/core"
)

func TestOfferIgnore(t *testing.T) {
	for _, c := range []struct {
		name, old, answer, want string
		git, asks               bool
	}{
		{"yes", "/bin/", "y\n", "/bin/\n.shrews/\n", true, true},
		{"yes without a file", "", "YES\n", ".shrews/\n", true, true},
		{"no", "/bin/\n", "\n", "/bin/\n", true, true},
		{"end of input", "/bin/\n", "", "/bin/\n", true, true},
		{"already there", ".shrews/\n", "y\n", ".shrews/\n", true, false},
		{"no repository", "", "y\n", "", false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := repo(t)
			if c.git {
				if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
					t.Fatalf("%v %s", err, out)
				}
			}
			file := filepath.Join(dir, ".gitignore")
			if c.old != "" {
				if err := os.WriteFile(file, []byte(c.old), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			x, err := core.Open(dir) // the folder and its own .gitignore exist when we ask
			if err != nil {
				t.Fatal(err)
			}
			defer x.Close()
			for i, asks := range []bool{c.asks, false} { // never a second time
				var out bytes.Buffer
				if err := offerIgnore(context.Background(), dir, strings.NewReader(c.answer), &out); err != nil {
					t.Fatal(err)
				}
				if got := out.Len() > 0; got != asks {
					t.Errorf("run %d: asked = %v", i, got)
				}
			}
			if b, _ := os.ReadFile(file); string(b) != c.want {
				t.Errorf("got %q, want %q", b, c.want)
			}
		})
	}
}

func TestAskStopsWithContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r, w := io.Pipe() // no answer comes
	defer w.Close()
	if ask(ctx, r, io.Discard, "?") {
		t.Error("a stop is not a yes")
	}
}

func TestHome(t *testing.T) {
	x, err := core.Open(repo(t))
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for name, text := range map[string]string{"a/a.go": "package a\n\nfunc OnlyHere() {}\n", "b/b.go": "package b\n\nfunc B() { a.OnlyHere() }\n"} {
		if err := os.MkdirAll(filepath.Join(x.Root, filepath.Dir(name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(x.Root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", "") // no browser starts
	var m tea.Model = home{ctx: ctx, x: x, view: viewport.New(), live: true, dirs: folders{open: map[string]bool{}}}
	send := func(msg tea.Msg) (cmd tea.Cmd) { m, cmd = m.Update(msg); return cmd }
	see := func(want string) {
		t.Helper()
		if s := m.View().Content; !strings.Contains(s, want) {
			t.Errorf("no %q in\n%s", want, s)
		}
	}
	send(tea.WindowSizeMsg{Width: 100, Height: 30})
	send(m.Init()())
	see("✓ index  3 files: 3 updated, 0 removed, 0 not parsed")
	see("✓ graph  3 folders, 1 connections: syntax only")
	see("files 3")
	send(tea.KeyPressMsg{Code: tea.KeyTab})
	see("╌╌ 1 ╌╌▶ a")
	send(tea.KeyPressMsg{Code: tea.KeyDown})

	send(tea.KeyPressMsg{Code: 'g', Text: "g"})
	see("graph: http://127.0.0.1:")
	url := m.(home).url
	send(tea.KeyPressMsg{Code: 'g', Text: "g"})
	if m.(home).url != url {
		t.Error("the second g starts a second server")
	}

	if err := os.WriteFile(filepath.Join(x.Root, "new.go"), []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := send(tea.KeyPressMsg{Code: 'r', Text: "r"})
	see("updating…")
	see("· [1/5] list")
	if send(tea.KeyPressMsg{Code: 'r', Text: "r"}) != nil {
		t.Error("a second r starts a second update")
	}
	send(cmd())
	send(tea.KeyPressMsg{Code: tea.KeyTab})
	send(tea.KeyPressMsg{Code: tea.KeyTab})
	see("files 4")

	send(tea.KeyPressMsg{Code: tea.KeyTab})
	send(tea.KeyPressMsg{Code: tea.KeyTab})
	see("› ✓ ▸ a  1 files")
	send(tea.KeyPressMsg{Code: tea.KeyDown})
	send(send(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})())
	see("› ✗ ▸ b")
	see("press r to update the index")
	send(send(tea.KeyPressMsg{Code: 'r', Text: "r"})())
	see("› ✗ ▸ b") // it stays in the list
	send(tea.KeyPressMsg{Code: tea.KeyTab})
	see("files 3")
	see("left out by .shrews/config.yaml: b/")

	if cmd := send(tea.KeyPressMsg{Code: 'q', Text: "q"}); cmd == nil || cmd() != tea.Quit() {
		t.Error("q does not quit")
	}
	cancel()
	send(m.Init()())
	see("error: ")
}

func TestHomeProgress(t *testing.T) {
	var m tea.Model = home{view: viewport.New(), busy: true}
	at := time.Now()
	see := func(want string) {
		t.Helper()
		if s := m.View().Content; !strings.Contains(s, want) {
			t.Errorf("no %q in\n%s", want, s)
		}
	}
	for _, msg := range []tea.Msg{
		tea.WindowSizeMsg{Width: 100, Height: 30},
		message("[1/5] list: started"), message("[a].h: the syntax tree is too deep"),
		core.State{N: 1, Phase: "[1/5] list", Start: at, Now: at},
		core.State{N: 2, Phase: "[2/5] parse", Total: 100, Start: at.Add(3 * time.Second), Now: at.Add(3 * time.Second)},
		core.State{N: 2, Phase: "[2/5] parse", Done: 50, Total: 100, Rate: 5, Start: at.Add(3 * time.Second), Now: at.Add(13 * time.Second)},
	} {
		m, _ = m.Update(msg)
	}
	see("✓ [1/5] list: 3s")
	see("▸ [2/5] parse: 50/100 files (50%), 5 files/s, 10s, ETA 10s")
	see(strings.Repeat("█", 25) + strings.Repeat("░", 25))
	see("· [3/5] save")
	see("[a].h: the syntax tree is too deep")
	if s := m.View().Content; strings.Contains(s, "started") {
		t.Errorf("a phase is there two times:\n%s", s)
	}
	m, _ = m.Update(core.State{N: 3, Phase: "[3/5] save", Start: at.Add(23 * time.Second), Now: at.Add(23 * time.Second)})
	see("✓ [2/5] parse: 100/100 files (100%), 5 files/s, 20s")
	m, _ = m.Update(core.State{})
	see("✓ [3/5] save: 0s")
	see("▸ reading the graph…")
	m, _ = m.Update(loaded{pages: [2]string{"ready\n", ""}})
	see("last update:")
	see("✓ [3/5] save: 0s")
	m, _ = m.Update(core.State{N: 1, Phase: "[1/5] list", Start: at, Now: at})
	if n := len(m.(home).steps); n != 1 {
		t.Errorf("%d phases after a new start, want 1", n)
	}
}

func TestSummary(t *testing.T) {
	g := &core.Graph{Nodes: make([]core.Node, 2), Edges: []core.Edge{{P: "exact"}, {P: "syntax"}}, Truncated: true}
	s := summary(core.Stats{TooLarge: 7, MaxSize: 2 << 20}, g, time.Second)
	for _, want := range []string{"2 connections, only the most connected: 1 exact, 1 syntax", "! 7 files are larger than max-size (2 MB)"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in %s", want, s)
		}
	}
	if s := summary(core.Stats{}, &core.Graph{}, 0); !strings.Contains(s, "– graph  no connections") {
		t.Error(s)
	}
}
