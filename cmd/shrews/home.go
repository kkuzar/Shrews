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
	"regexp"
	"strings"
	"time"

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

// home is the screen of `shrews tui`, and of `shrews` without a command.
type home struct {
	ctx   context.Context
	x     *core.Index
	view  viewport.Model
	pages [2]string // see tabs
	page  int
	live  bool         // `shrews tui`: with the progress and all numbers
	busy  bool         // an update runs, and live
	steps []core.State // the phases of the last update
	runs  bool         // the last one of steps still runs
	log   []string     // the last messages
	dirs  folders
	note  string
	url   string // of the graph server, after the first use
}

var tabs = []string{"Index", "Graph", "Folders"} // Folders only if live

const foldersPage = 2

func (h home) tabs() []string {
	if h.live {
		return tabs
	}
	return tabs[:foldersPage]
}

type loaded struct {
	pages [2]string
	dirs  []core.Folder
	err   error
}

type message string

var phaseLine = regexp.MustCompile(`^\[\d+/\d+\] `)

// runHome shows the screen until the user leaves it. With live = false the index is ready.
func runHome(ctx context.Context, x *core.Index, in io.Reader, out io.Writer, live bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel() // stops the update, then x.Close waits for its end
	h := home{ctx: ctx, x: x, view: viewport.New(), live: live, busy: live, dirs: folders{open: map[string]bool{}}}
	if !live {
		h.note = "reading the graph…"
	}
	p := tea.NewProgram(h, tea.WithContext(ctx), tea.WithInput(in), tea.WithOutput(out))
	x.Log, x.Live = func(string, ...any) {}, nil // they would write over the screen
	if live {
		x.Log = func(f string, a ...any) { p.Send(message(fmt.Sprintf(f, a...))) }
		x.Live = func(s core.State) { p.Send(s) }
	}
	m, err := p.Run()
	if m, ok := m.(home); ok && m.busy {
		fmt.Fprintln(out, "stopping the update; Ctrl+C stops it at once")
	}
	return err
}

func (h home) load() tea.Msg {
	t := time.Now()
	st, err := h.x.Update(h.ctx, true)
	if err != nil {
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
	var dirs []core.Folder
	if h.live {
		if dirs, err = h.x.Folders(); err != nil {
			return loaded{err: err}
		}
		status = summary(st, g, time.Since(t)) + status
	}
	return loaded{pages: [2]string{status, draw(g)}, dirs: dirs}
}

// summary tells what is ready: the index, and the graph that comes from it.
func summary(st core.Stats, g *core.Graph, took time.Duration) string {
	exact, more := 0, ""
	for _, e := range g.Edges {
		if e.P == "exact" {
			exact++
		}
	}
	if g.Truncated {
		more = ", only the most connected"
	}
	s := fmt.Sprintf("✓ index  %d files: %d updated, %d removed, %d not parsed, in %s\n", st.Files, st.Updated, st.Removed, st.Failed, took.Round(time.Millisecond))
	switch {
	case len(g.Edges) == 0:
		s += "– graph  no connections between folders; press g for files and symbols\n"
	case exact == 0:
		s += fmt.Sprintf("✓ graph  %d folders, %d connections%s: syntax only, `shrews scip` adds exact ones\n", len(g.Nodes), len(g.Edges), more)
	default:
		s += fmt.Sprintf("✓ graph  %d folders, %d connections%s: %d exact, %d syntax\n", len(g.Nodes), len(g.Edges), more, exact, len(g.Edges)-exact)
	}
	if st.Ignored != "" {
		s += "✗ left out by " + core.LocalConfig + ": " + st.Ignored + "\n"
	}
	if t := st.Skipped(); t != "" {
		s += "! " + t
	}
	return s + "\n"
}

// step adds the state of a phase. The start of a phase is the end of the phase before.
func (h *home) step(s core.State) {
	n := len(h.steps)
	switch {
	case n > 0 && h.steps[n-1].N == s.N:
		h.steps[n-1] = s
		return
	case n > 0 && h.steps[n-1].N > s.N:
		h.steps, h.log = nil, nil // a new update
	case n > 0:
		h.steps[n-1] = finish(h.steps[n-1], s.Start)
	}
	h.steps = append(h.steps, s)
}

func finish(s core.State, at time.Time) core.State {
	s.Now, s.Done, s.Rate = at, s.Total, 0
	if d := at.Sub(s.Start).Seconds(); d > 0 {
		s.Rate = float64(s.Total) / d
	}
	return s
}

// progress shows all phases, with a bar for the phase that runs.
func (h home) progress() string {
	var b strings.Builder
	last := 0
	for i, s := range h.steps {
		mark := "✓"
		if h.runs && i == len(h.steps)-1 {
			mark = "▸"
		}
		fmt.Fprintf(&b, "%s %s\n", mark, s)
		if last = s.N; mark == "▸" && s.Total > 0 {
			const width = 50
			full := int(width * s.Done / s.Total)
			fmt.Fprintf(&b, "  %s%s\n", strings.Repeat("█", full), strings.Repeat("░", width-full))
		}
	}
	if h.busy && len(h.steps) > 0 && !h.runs {
		b.WriteString("▸ reading the graph…\n")
	} else if h.busy {
		for i, name := range core.Phases[last:] {
			fmt.Fprintf(&b, "· [%d/%d] %s\n", last+i+1, len(core.Phases), name)
		}
	}
	if h.busy {
		b.WriteString("\n" + strings.Join(h.log, "\n"))
	}
	return b.String()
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
	case core.State:
		if h.runs = msg.N > 0; h.runs {
			h.step(msg)
		}
		return h, nil
	case message:
		if !phaseLine.MatchString(string(msg)) { // the list has the phases
			h.log = append(h.log, string(msg))
			h.log = h.log[max(0, len(h.log)-8):]
		}
		return h, nil
	case loaded:
		h.busy = false
		if h.note = ""; msg.err != nil {
			h.note = "error: " + msg.err.Error()
			return h, nil
		}
		h.pages = msg.pages
		if n := len(h.steps); n > 0 {
			h.pages[0] += "\nlast update:\n" + h.progress()
		}
		h.dirs.all, h.dirs.changed = msg.dirs, false
		h.dirs.at = min(h.dirs.at, max(0, len(h.dirs.rows())-1))
		h.show()
		return h, nil
	case toggled:
		h.note = h.dirs.done(msg)
		return h, nil
	case tea.KeyPressMsg:
		if h.page == foldersPage && !h.busy {
			switch k := msg.String(); k {
			case "up", "down", "left", "right", "h", "j", "k", "l", "enter", "space":
				return h, h.dirs.key(h.x, k)
			}
		}
		switch msg.String() {
		case "q", "esc", "ctrl+c":
			return h, tea.Quit
		case "tab":
			h.page = (h.page + 1) % len(h.tabs())
			h.show()
			h.view.GotoTop()
			return h, nil
		case "r":
			if h.busy {
				return h, nil
			}
			h.busy, h.note, h.steps, h.log = h.live, "updating…", nil, nil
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

func (h *home) show() {
	if h.page < foldersPage {
		h.view.SetContent(h.pages[h.page])
	}
}

func (h home) View() tea.View {
	bar := lipgloss.NewStyle().Bold(true).Render("shrews ")
	for i, t := range h.tabs() {
		bar += lipgloss.NewStyle().Padding(0, 1).Reverse(i == h.page).Render(t)
	}
	help := "tab page · ↑↓ scroll · g graph in the browser · r update · q quit"
	if h.page == foldersPage {
		help = "tab page · ↑↓ move · →← open, close · space in or out · r update the index · q quit"
	}
	keys := lipgloss.NewStyle().Faint(true).Render(help)
	body := h.view.View()
	if h.busy || h.page == foldersPage {
		if body = h.progress(); !h.busy {
			body = h.dirs.view(h.view.Height())
		}
		size := lipgloss.NewStyle().MaxWidth(h.view.Width())
		body = size.Height(h.view.Height()).MaxHeight(h.view.Height()).Render(body)
	}
	v := tea.NewView(bar + "\n\n" + body + "\n" + h.note + "\n" + keys)
	v.AltScreen = true
	return v
}
