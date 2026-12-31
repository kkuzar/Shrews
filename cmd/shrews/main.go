// Command shrews indexes a code repository and answers short questions about it.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/charmbracelet/x/term"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kkuzar/Shrews/internal/core"
	"github.com/kkuzar/Shrews/internal/ui"
)

var version = "" // the release build sets it

const help = `shrews: small, exact answers about code, for AI agents and people

Usage: shrews [-C DIR] [COMMAND]
Exit codes: 0 success, 1 no match, 2 error.

Without a command, on a terminal: make or update the index, and tell what to do next.

Questions (the first one makes the index; changed files are always read again)
%s

Index
index             make or update the index in .shrews/, also for the main and the base branch: only files that differ.
                  It skips what .gitignore ignores, and node_modules/.
                  -only PATH      index only this folder or pattern (repeat it for more)
                  -exclude PATH   leave this folder or pattern out (repeat it for more)
                  -add PATH       also index this folder or file when Git ignores it: -add node_modules/react
                  -all            forget -only, -exclude and -add. Without flags, the last choice stays.
                  -branches       also index all local branches that are not merged into main, and let each Git
                                  worktree use this index: it adds only the files that differ. The choice stays;
                                  -branches=false ends it
                  A .shrewsrc file in the root does the same for the full team. Its lines are:
                  include src/ | exclude *.gen.go | max-size 5MB (default: 2MB)
                  .shrews/config.yaml is for you only; it leaves out .*/ (not .github/) and graphify-out/
scip [FILE...]    run the installed SCIP indexers, or import SCIP files, for [exact] answers
status            show what the index holds, and the progress of an index that runs in another process
                  -skipped lists the files that are larger than max-size
clean             delete all indexes, the graph data, the SCIP data and the log; .shrews/config.yaml stays
report            print speed, memory and hit rates to share: rounded numbers, no names, no paths. Nothing is sent.
                  -bench also measures questions that it makes itself, about one minute
                  -delete removes the local log behind it; SHREWS_LOG=off stops that log

View and connect
tui               open a screen that shows the progress of the index, then all its numbers and the graph;
                  its page Folders puts folders in the index or leaves them out
graph [FOCUS]     open the relationship view. -level dir|file|symbol -depth N -limit N -addr HOST:PORT
                  -html FILE writes one page to share, -json writes the data, -no-open does not start a browser
                  -in BRANCH shows a different branch
                  -new makes the map of a large repository again after a change; without it, the old one shows at once
mcp               run an MCP server on stdin and stdout
agents            -install teaches Claude Code and Codex to use Shrews, in all repositories:
                  it writes a section in ~/.claude/CLAUDE.md and ~/.codex/AGENTS.md, and replaces an old one
                  Without it, print the same as a skill for each other agent: save it as shrews/SKILL.md
                  in the folder where that agent reads skills
version

`

const agents = `## Code search: shrews

` + "```" + `
%s
` + "```" + `

- Use ` + "`shrews show A B C`" + ` for definitions. For a common name, use ` + "`Type.name`" + ` or ` + "`path/to/file:name`" + `.
- Use ` + "`shrews refs NAME`" + ` for uses and ` + "`shrews calls NAME`" + ` for call relationships.
- Use ` + "`shrews find WORDS`" + ` when the name is unknown.
- For plain text, logs, or a known file, use ` + "`rg`" + ` or read the file directly.
- Code on a different branch: add ` + "`-in BRANCH`" + `. Do not check it out.
- Before a merge, a rebase or a pull request: ` + "`shrews merge`" + `. It finds changed functions that Git merges without a conflict, but that break their users.
- In a Git worktree, ask as usual. If Shrews says that the worktree gets a full index of its own, tell the user about ` + "`shrews index -branches`" + `.
- %s
`

// skill stands before the instructions, so that they are a SKILL.md file for all agents that read skills.
const skill = `---
name: shrews
description: Use shrews show for definitions, refs for uses, calls for call relationships, and find when the name is unknown. Use rg or direct reads for plain text, logs, and known files.
---

`

var errNoMatch = errors.New("no match")

func main() {
	slog.SetDefault(slog.New(slog.DiscardHandler)) // Zoekt reports each shard
	// A reader such as head can close the progress pipe during an index build.
	pipe := make(chan os.Signal, 1)
	signal.Notify(pipe, syscall.SIGPIPE)
	defer signal.Stop(pipe)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	context.AfterFunc(ctx, stop) // a second Ctrl+C does not wait for the end of the work
	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		stop()
		if errors.Is(err, errNoMatch) {
			os.Exit(1)
		}
		fmt.Fprintln(os.Stderr, "shrews:", err)
		os.Exit(2)
	}
}

func run(ctx context.Context, args []string, in io.Reader, out, log io.Writer) error {
	dir := "."
	if len(args) >= 2 && args[0] == "-C" {
		dir, args = args[1], args[2:]
	}
	cmd, tty := "help", isTerminal(in) && isTerminal(out)
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	} else if tty {
		cmd = ""
	}
	switch cmd {
	case "help", "-h", "--help":
		fmt.Fprintf(out, help, core.Usage)
		return nil
	case "version", "-v", "--version":
		fmt.Fprintln(out, "shrews", versionText())
		return nil
	case "agents":
		text := fmt.Sprintf(agents, "shrews "+strings.ReplaceAll(core.Usage, "\n", "\nshrews "), core.Labels)
		switch strings.Join(args, " ") {
		case "":
			fmt.Fprint(out, skill+text)
			return nil
		case "-install":
			return installAgents(out, text)
		}
		return errors.New("`shrews agents` has the option -install only")
	case "", "tui", "s", "search", "find", "show", "refs", "calls", "merge", "index", "scip", "status", "graph", "mcp", "report", "clean", "--clean":
	default:
		return fmt.Errorf("unknown command %q; see `shrews help`", cmd)
	}
	if cmd == "tui" && !tty {
		return errors.New("`shrews tui` needs a terminal; use `shrews index` and `shrews status`")
	}
	root, err := core.FindRoot(dir)
	if err != nil {
		return err
	}
	if cmd == "clean" || cmd == "--clean" {
		if len(args) > 0 {
			return errors.New("`shrews clean` has no arguments; for a different folder, use `shrews -C DIR clean`")
		}
		found, err := core.Clean(root)
		if err != nil {
			return err
		}
		if !found {
			fmt.Fprintln(out, "no index in", root)
			return nil
		}
		fmt.Fprintln(out, "deleted", filepath.Join(root, ".shrews"))
		return nil
	}
	if (cmd == "" || cmd == "tui") && !exists(root, ".shrews") && !exists(root, ".git") && !ask(ctx, in, out, root+" is not a Git repository. Index all files in it?") {
		return nil
	}
	x, err := core.Open(root)
	if err != nil {
		return err
	}
	defer x.Close()
	x.Version = versionText()
	if cmd == "report" {
		switch strings.Join(args, " ") {
		case "-delete":
			return x.DeleteLog()
		case "", "-bench":
			if err := x.Report(ctx, out); err != nil || len(args) == 0 {
				return err
			}
			return x.Bench(ctx, out, time.Minute)
		}
		return errors.New("`shrews report` has the options -bench and -delete only")
	}
	var width func() int
	if isTerminal(log) {
		width = func() int {
			if w, _, err := term.GetSize(log.(*os.File).Fd()); err == nil && w > 0 {
				return w
			}
			return 80
		}
	}
	connect(x, log, width)
	if cmd == "mcp" {
		return serveMCP(ctx, x, in, out)
	}
	if cmd == "index" {
		if err := setScope(ctx, x, args); err != nil {
			return err
		}
	}
	if cmd == "status" {
		if len(args) == 1 && args[0] == "-skipped" {
			files, limit, err := x.TooLarge(ctx)
			fmt.Fprintf(out, "%d files are larger than max-size (%s)\n", len(files), core.MB(limit))
			for _, f := range files {
				fmt.Fprintln(out, f)
			}
			return err
		}
		if running := x.Running(ctx); running != "" { // an update would wait for it, or do its work
			s, err := x.Status(ctx)
			fmt.Fprint(out, running+s)
			return err
		}
	}
	if cmd == "tui" {
		return runHome(ctx, x, in, out)
	}
	t := time.Now()
	var st core.Stats
	if cmd == "s" || cmd == "search" {
		x, err = x.Prepare(ctx, append([]string{cmd}, args...))
	} else {
		st, err = x.Update(ctx, cmd == "" || cmd == "index" || cmd == "scip")
	}
	if err != nil {
		return err
	}
	switch cmd {
	case "", "index":
		if main := x.Main(); main != "" {
			x.Log("this worktree uses the index in %s, and adds only the files that differ", main)
		}
		for _, b := range x.Branches(ctx) {
			x.Log("branch %s: %d files differ, indexed for merge and -in", b.Name, b.Files)
		}
		if isTerminal(out) {
			fmt.Fprint(out, result(st, time.Since(t), x.Note(ctx), x.Exact(ctx)))
			return emptyScope(ctx, x, st, out)
		}
		fmt.Fprintf(out, "%d files: %d updated, %d removed, %d not parsed, in %s%s\n%s", st.Files, st.Updated, st.Removed, st.Failed, time.Since(t).Round(time.Millisecond), x.Note(ctx), st.Skipped())
		return emptyScope(ctx, x, st, out)
	case "scip":
		if len(args) > 0 {
			return x.ImportSCIP(ctx, args...)
		}
		return x.RunIndexers(ctx)
	case "status":
		s, err := x.Status(ctx)
		if st.Out > 0 {
			s += "left out: " + st.Ignored + "\n"
		}
		fmt.Fprint(out, s)
		if isTerminal(out) {
			fmt.Fprintln(log, "Explore: shrews tui, or shrews graph")
		}
		return err
	case "graph":
		return graph(ctx, x, args, out)
	}
	found, err := x.RunStatus(ctx, out, append([]string{cmd}, args...))
	if err == nil && !found {
		return errNoMatch
	}
	if err == nil && (cmd == "refs" || cmd == "calls") && isTerminal(out) {
		if ds, _ := x.Lookup(ctx, args[0]); len(ds) > 0 {
			fmt.Fprintln(log, "See the graph: shrews graph", args[0])
		}
	}
	return err
}

// result tells about an update on a terminal.
func result(st core.Stats, took time.Duration, note string, exact bool) string {
	unit := time.Millisecond
	if took >= time.Minute {
		unit = time.Second
	} else if took >= time.Second {
		unit = 100 * time.Millisecond
	}
	size := fmt.Sprintf("  %d files, %s%s\n", st.Files, took.Round(unit), note)
	warn := ""
	if st.Failed > 0 {
		warn += fmt.Sprintf("! %d files do not parse; only the text search has them\n", st.Failed)
	}
	if s := st.Skipped(); s != "" {
		warn += "! " + s
	}
	if st.Updated+st.Removed == 0 {
		return "✓ Up to date" + size + warn + "  shrews tui · shrews help\n"
	}
	if st.Out > 0 {
		warn += fmt.Sprintf("  left out: %d folders and files, see shrews status\n", st.Out)
	}
	s := "✓ Ready" + size + warn + `
  Ask      shrews find WORDS
  Explore  shrews tui         graph, source, folders and numbers
  Agents   shrews agents -install     for Claude Code and Codex
`
	if !exact {
		s += "\n! Uses are matched by name. For compiler data: shrews scip\n"
	}
	return s
}

// emptyScope explains an index without files: -only does not find what Git ignores.
func emptyScope(ctx context.Context, x *core.Index, st core.Stats, out io.Writer) error {
	_, s, err := x.Scope(ctx)
	if err != nil || st.Files > 0 {
		return err
	}
	for _, p := range s.Include {
		if exists(x.Root, p) {
			fmt.Fprintf(out, "! -only %s finds no file: Git or a rule leaves it out. To index it: shrews index -all -add %s\n", p, p)
		}
	}
	return nil
}

// connect sends the messages and the progress of x to w. width is nil when w is not a terminal.
func connect(x *core.Index, w io.Writer, width func() int) {
	var mu sync.Mutex
	live := func(s string) {
		n := max(1, width()-1) // a full line would wrap
		fmt.Fprintf(w, "\r%-*.*s\r", n, n, s)
	}
	x.Log = func(f string, a ...any) {
		mu.Lock()
		defer mu.Unlock()
		if width != nil {
			live("")
		}
		fmt.Fprintf(w, "shrews: "+f+"\n", a...)
	}
	if width != nil {
		x.Live = func(s core.State) {
			mu.Lock()
			defer mu.Unlock()
			if s.N == 0 {
				live("")
			} else {
				live("shrews: " + s.String())
			}
		}
	}
}

type list []string

func (l *list) String() string     { return strings.Join(*l, " ") }
func (l *list) Set(s string) error { *l = append(*l, s); return nil }

func setScope(ctx context.Context, x *core.Index, args []string) error {
	var only, exclude, add list
	f := flag.NewFlagSet("index", flag.ContinueOnError)
	f.Var(&only, "only", "index only this folder or pattern")
	f.Var(&exclude, "exclude", "leave this folder or pattern out")
	f.Var(&add, "add", "also index this folder or file, when Git ignores it")
	all := f.Bool("all", false, "forget -only, -exclude and -add")
	branches := f.Bool("branches", false, "all local branches that are not merged, and the worktrees")
	if err := f.Parse(args); err != nil {
		return err
	}
	var err error
	f.Visit(func(g *flag.Flag) {
		if g.Name == "branches" {
			err = x.SetBranches(ctx, *branches)
		}
	})
	if err != nil {
		return err
	}
	only = append(only, f.Args()...) // `shrews index src lib` is the same as -only src -only lib
	if len(only)+len(exclude)+len(add) == 0 && !*all {
		return nil
	}
	_, s, err := x.Scope(ctx)
	if err != nil {
		return err
	}
	if *all {
		s = core.Scope{}
	}
	if len(only)+len(exclude) > 0 {
		s.Include, s.Exclude = only, exclude
	}
	for _, p := range add {
		if !slices.Contains(s.Add, p) {
			s.Add = append(s.Add, p)
		}
	}
	return x.SetScope(ctx, s)
}

func versionText() string {
	if version != "" {
		return version
	}
	if b, ok := debug.ReadBuildInfo(); ok {
		return b.Main.Version
	}
	return "unknown"
}

func graph(ctx context.Context, x *core.Index, args []string, out io.Writer) error {
	f := flag.NewFlagSet("graph", flag.ContinueOnError)
	level := f.String("level", "", "dir, file or symbol")
	depth := f.Int("depth", 1, "steps around the focus")
	limit := f.Int("limit", 300, "maximum number of nodes")
	html := f.String("html", "", "write one page to this file")
	asJSON := f.Bool("json", false, "write the data")
	addr := f.String("addr", "127.0.0.1:0", "address of the local server")
	noOpen := f.Bool("no-open", false, "do not start a browser")
	in := f.String("in", "", "a different branch")
	fresh := f.Bool("new", false, "make the map again after a change")
	if err := f.Parse(args); err != nil {
		return err
	}
	focus := f.Arg(0)
	if f.NArg() > 1 { // flags after the focus
		if err := f.Parse(f.Args()[1:]); err != nil {
			return err
		}
	}
	if *level == "" {
		if *level = "dir"; focus != "" {
			*level = "symbol"
		}
	}
	if *in != "" {
		s, err := x.On(ctx, *in)
		if err != nil {
			return err
		}
		defer s.Close()
		x = s
	}
	if *fresh {
		if err := x.Remap(ctx); err != nil {
			return err
		}
	}
	if *html != "" || *asJSON {
		g, err := x.Graph(ctx, *level, focus, *depth, *limit)
		if err != nil {
			return err
		}
		if g.Old {
			x.Log("the map is from before the last change; add -new to make it new")
		}
		if *asJSON {
			return json.NewEncoder(out).Encode(g)
		}
		page, err := ui.Export(g)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "%s: %d nodes, %d edges\n", *html, len(g.Nodes), len(g.Edges))
		return os.WriteFile(*html, []byte(page), 0o644)
	}
	url, done, err := serve(ctx, x, *addr)
	if err != nil {
		return err
	}
	url += fmt.Sprintf("#level=%s&focus=%s", *level, focus)
	fmt.Fprintf(out, "%s\nPress Ctrl+C to stop.\n", url)
	if !*noOpen {
		openBrowser(url)
	}
	if err := <-done; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// serve starts the server of the relationship view. It stops with ctx.
func serve(ctx context.Context, x *core.Index, addr string) (url string, done <-chan error, err error) {
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return "", nil, err
	}
	if !l.Addr().(*net.TCPAddr).IP.IsLoopback() {
		_ = l.Close()
		return "", nil, errors.New("the view shows source code without a password, so -addr must be a loopback address")
	}
	srv := &http.Server{Handler: ui.Handler(x), ReadHeaderTimeout: 10 * time.Second}
	c := make(chan error, 1)
	go func() { <-ctx.Done(); _ = srv.Close() }()
	go func() { c <- srv.Serve(l) }()
	return "http://" + l.Addr().String() + "/", c, nil
}

func openBrowser(url string) {
	name, args := "xdg-open", []string{url}
	switch runtime.GOOS {
	case "darwin":
		name = "open"
	case "windows":
		name, args = "rundll32", []string{"url.dll,FileProtocolHandler", url}
	}
	_ = exec.Command(name, args...).Start() // the URL is on the screen if this fails
}

type question struct {
	Q []string `json:"q" jsonschema:"one or more questions, for example [\"show Store.Open\", \"refs Close -n 20\"]"`
}

// serveMCP has one tool with a list of questions: a short description and few round trips.
func serveMCP(ctx context.Context, x *core.Index, in io.Reader, out io.Writer) error {
	s := mcp.NewServer(&mcp.Implementation{Name: "shrews", Version: versionText()}, &mcp.ServerOptions{
		Instructions: "Use show for definitions, refs for uses, calls for call relationships, and find when the name is unknown. " +
			"Qualify common names with Type.name or path/to/file:name. Put several questions in one call. " +
			"Use rg or read files directly for plain text, logs, and known files.",
	})
	no := false
	mcp.AddTool(s, &mcp.Tool{
		Name:        "shrews",
		Description: "Ask about the code of this repository. Each question is one command:\n" + core.Usage + "\nAdd -n N to change the number of results. " + core.Labels,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &no},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a question) (*mcp.CallToolResult, any, error) {
		var args []string
		if len(a.Q) == 1 {
			args = strings.Fields(a.Q[0])
		}
		x, err := x.Prepare(ctx, args)
		if err != nil {
			return nil, nil, err
		}
		var b strings.Builder
		for _, q := range a.Q {
			if len(a.Q) > 1 {
				fmt.Fprintf(&b, "## %s\n", q)
			}
			if err := x.Run(ctx, &b, strings.Fields(q)); err != nil {
				fmt.Fprintf(&b, "error: %v\n", err)
			}
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: b.String()}}}, nil, nil
	})
	return s.Run(ctx, &mcp.IOTransport{Reader: io.NopCloser(in), Writer: nopCloser{out}})
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }
