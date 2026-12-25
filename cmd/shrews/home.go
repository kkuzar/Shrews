package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/term"

	"github.com/kkuzar/Shrews/internal/core"
)

func isTerminal(v any) bool {
	f, ok := v.(*os.File)
	return ok && term.IsTerminal(f.Fd())
}

// ask puts a question. Only a clear yes is a yes.
func ask(ctx context.Context, in io.Reader, out io.Writer, question string) bool {
	fmt.Fprint(out, question+" [y/N] ")
	answer := make(chan string, 1)
	go func() { // a read does not stop for Ctrl+C
		s, _ := bufio.NewReader(in).ReadString('\n')
		answer <- strings.ToLower(strings.TrimSpace(s))
	}()
	select {
	case <-ctx.Done():
		return false
	case s := <-answer:
		return s == "y" || s == "yes"
	}
}

func exists(root, name string) bool {
	_, err := os.Stat(filepath.Join(root, name))
	return err == nil
}

// offerIgnore asks one time if .gitignore must name the index folder.
func offerIgnore(ctx context.Context, root string, in io.Reader, out io.Writer) error {
	const no = ".shrews/no-gitignore" // the user said no
	var exit *exec.ExitError
	// Without a / at the end: with it, Git also reads .shrews/.gitignore.
	err := exec.CommandContext(ctx, "git", "-C", root, "check-ignore", "-q", ".shrews").Run()
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || exists(root, no) { // 1 = not ignored; other codes: no repository
		return nil
	}
	yes := ask(ctx, in, out, "Git does not see .shrews/, because the folder ignores itself. Add it to .gitignore too?")
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !yes {
		return os.WriteFile(filepath.Join(root, no), nil, 0o644)
	}
	file := filepath.Join(root, ".gitignore")
	old, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(old) > 0 && !bytes.HasSuffix(old, []byte("\n")) {
		old = append(old, '\n')
	}
	return os.WriteFile(file, append(old, ".shrews/\n"...), 0o644)
}

// home is the screen of `shrews` without a command.
type home struct {
	ctx   context.Context
	x     *core.Index
	view  viewport.Model
	pages [2]string // see tabs
	page  int
	note  string
	url   string // of the graph server, after the first use
}

var tabs = [2]string{"Index", "Graph"}

type loaded struct {
	pages [2]string
	err   error
}

func (h home) load() tea.Msg {
	if _, err := h.x.Update(h.ctx, true); err != nil {
		return loaded{err: err}
	}
	status, err := h.x.Status(h.ctx)
	if err != nil {
		return loaded{err: err}
	}
	g, err := h.x.Graph(h.ctx, "dir", "", 1, 300)
	if err != nil {
		return loaded{err: err}
	}
	return loaded{pages: [2]string{status, draw(g)}}
}

// draw shows each folder with the folders that it uses.
func draw(g *core.Graph) string {
	names, uses := map[int64]string{}, map[int64][]core.Edge{}
	for _, n := range g.Nodes {
		names[n.ID] = n.Name
	}
	for _, e := range g.Edges {
		uses[e.S] = append(uses[e.S], e)
	}
	var b strings.Builder
	for _, n := range g.Nodes {
		fmt.Fprintf(&b, "%s  (used by %d)\n", lipgloss.NewStyle().Bold(true).Render(n.Name), n.In)
		for i, e := range uses[n.ID] {
			branch, line := "├", "──"
			if i == len(uses[n.ID])-1 {
				branch = "└"
			}
			if e.P != "exact" {
				line = "╌╌"
			}
			fmt.Fprintf(&b, "  %s%s %d %s▶ %s\n", branch, line, e.N, line, names[e.T])
		}
	}
	if g.Truncated {
		b.WriteString("… only the folders with the most connections\n")
	}
	return b.String() + "\n── exact   ╌╌ syntax   the number counts the uses\n"
}

func (h home) Init() tea.Cmd { return h.load }

func (h home) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		h.view.SetWidth(msg.Width)
		h.view.SetHeight(max(1, msg.Height-4)) // tabs, note, keys and one empty line
		return h, nil
	case loaded:
		if h.note = ""; msg.err != nil {
			h.note = "error: " + msg.err.Error()
			return h, nil
		}
		h.pages = msg.pages
		h.view.SetContent(h.pages[h.page])
		return h, nil
	case tea.KeyPressMsg:
		switch msg.String() {
		case "q", "esc", "ctrl+c":
			return h, tea.Quit
		case "tab":
			h.page = (h.page + 1) % len(tabs)
			h.view.SetContent(h.pages[h.page])
			h.view.GotoTop()
			return h, nil
		case "r":
			h.note = "updating…"
			return h, h.load
		case "g":
			if h.url == "" {
				url, _, err := serve(h.ctx, h.x, "127.0.0.1:0")
				if err != nil {
					h.note = "error: " + err.Error()
					return h, nil
				}
				h.url = url
			}
			h.note = "graph: " + h.url
			openBrowser(h.url)
			return h, nil
		}
	}
	var cmd tea.Cmd
	h.view, cmd = h.view.Update(msg)
	return h, cmd
}

func (h home) View() tea.View {
	bar := lipgloss.NewStyle().Bold(true).Render("shrews ")
	for i, t := range tabs {
		bar += lipgloss.NewStyle().Padding(0, 1).Reverse(i == h.page).Render(t)
	}
	keys := lipgloss.NewStyle().Faint(true).Render("tab page · ↑↓ scroll · g graph in the browser · r update · q quit")
	v := tea.NewView(bar + "\n\n" + h.view.View() + "\n" + h.note + "\n" + keys)
	v.AltScreen = true
	return v
}
