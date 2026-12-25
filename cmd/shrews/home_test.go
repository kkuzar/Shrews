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
	var m tea.Model = home{ctx: ctx, x: x, view: viewport.New()}
	send := func(msg tea.Msg) (cmd tea.Cmd) { m, cmd = m.Update(msg); return cmd }
	see := func(want string) {
		t.Helper()
		if s := m.View().Content; !strings.Contains(s, want) {
			t.Errorf("no %q in\n%s", want, s)
		}
	}
	send(tea.WindowSizeMsg{Width: 100, Height: 30})
	send(m.Init()())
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
	send(cmd())
	send(tea.KeyPressMsg{Code: tea.KeyTab})
	see("files 4")

	if cmd := send(tea.KeyPressMsg{Code: 'q', Text: "q"}); cmd == nil || cmd() != tea.Quit() {
		t.Error("q does not quit")
	}
	cancel()
	send(m.Init()())
	see("error: ")
}
