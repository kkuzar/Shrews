package core

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/bmatcuk/doublestar/v4"
)

// ConfigName is the optional configuration file in the root of a repository.
const ConfigName = ".shrewsrc"

// Scope says which files are in the index. Patterns have the format of .gitignore.
type Scope struct {
	Include []string `json:"include,omitempty"` // empty = all files
	Exclude []string `json:"exclude,omitempty"`
	Add     []string `json:"add,omitempty"` // folders and files that Git or a built-in rule leaves out
	MaxSize int64    `json:"-"`
}

func (s Scope) String() string {
	t := ""
	if len(s.Include) > 0 {
		t = "only " + strings.Join(s.Include, " ")
	}
	if len(s.Exclude) > 0 {
		t = strings.TrimSpace(t + " without " + strings.Join(s.Exclude, " "))
	}
	return t
}

// parseSize reads a number of MB, such as 5MB.
func parseSize(s string) (int64, error) {
	n, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(strings.ToUpper(s), "MB")), 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("max-size needs a number of MB, such as 5MB, not %q", s)
	}
	return int64(n * (1 << 20)), nil
}

// readConfig reads lines such as `include src/`, `exclude *.gen.go` and `max-size 5MB`.
func readConfig(file string) (Scope, error) {
	var s Scope // MaxSize = 0: not in the file
	b, err := os.ReadFile(file)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	for i, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l == "" || l[0] == '#' {
			continue
		}
		key, val, _ := strings.Cut(l, " ")
		val = strings.TrimSpace(val)
		switch {
		case val == "":
			return s, fmt.Errorf("%s:%d: %q has no value", ConfigName, i+1, key)
		case key == "include":
			s.Include = append(s.Include, val)
		case key == "exclude":
			s.Exclude = append(s.Exclude, val)
		case key == "max-size":
			if s.MaxSize, err = parseSize(val); err != nil {
				return s, fmt.Errorf("%s:%d: %w", ConfigName, i+1, err)
			}
		default:
			return s, fmt.Errorf("%s:%d: unknown word %q; use include, exclude or max-size", ConfigName, i+1, key)
		}
	}
	return s, nil
}

// SetScope stores the choice of `shrews index -only -exclude -add`. An empty scope selects all files again.
func (x *Index) SetScope(ctx context.Context, s Scope) error {
	if x.base != nil {
		return x.notHere("index")
	}
	for i, p := range s.Include { // allow ./src and paths from the shell
		s.Include[i] = strings.TrimPrefix(filepath.ToSlash(p), "./")
	}
	if _, err := compile("", append(append([]string{}, s.Include...), s.Exclude...)); err != nil {
		return err
	}
	for i, p := range s.Add {
		p = path.Clean(filepath.ToSlash(p))
		if !filepath.IsLocal(p) || p == "." || slices.ContainsFunc(strings.Split(p, "/"), func(d string) bool { return skipDirs[d] }) {
			return fmt.Errorf("-add needs a folder or a file in the repository, not %q", p)
		}
		if _, err := os.Stat(x.path(p)); err != nil {
			return fmt.Errorf("-add: %w", err)
		}
		s.Add[i] = p
	}
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = x.db.ExecContext(ctx, "INSERT INTO meta VALUES('scope',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v", string(b))
	return err
}

// Scope returns the stored choice together with the configuration file.
func (x *Index) Scope(ctx context.Context) (conf, flags Scope, err error) {
	if conf, err = readConfig(x.path(ConfigName)); err != nil {
		return conf, flags, err
	}
	var v string
	if x.full().db.QueryRowContext(ctx, "SELECT v FROM meta WHERE k='scope'").Scan(&v) == nil {
		err = json.Unmarshal([]byte(v), &flags)
	}
	return conf, flags, err
}

// Note reminds the reader that the index does not hold all files.
func (x *Index) Note(ctx context.Context) string {
	conf, flags, err := x.Scope(ctx)
	s := strings.TrimSpace(conf.String() + " " + flags.String())
	if err != nil || s == "" {
		return ""
	}
	return " (the index is partial: " + s + ")"
}

type rule struct {
	glob     string // for the full path; for the last part of the path if name = true
	name     bool
	plain    bool // the glob has no special characters after an optional first *
	neg, dir bool
}

func (r *rule) match(p string) bool {
	if r.name {
		p = p[strings.LastIndexByte(p, '/')+1:]
	}
	if r.plain { // most rules: a name or *.ext
		if tail, ok := strings.CutPrefix(r.glob, "*"); ok {
			return strings.HasSuffix(p, tail)
		}
		return p == r.glob
	}
	ok, _ := doublestar.Match(r.glob, p)
	return ok
}

// compile changes .gitignore lines, valid below the folder base, to globs for full paths.
func compile(base string, lines []string) ([]rule, error) {
	var rs []rule
	for _, l := range lines {
		l = strings.TrimRight(l, " \t\r")
		if l == "" || l[0] == '#' {
			continue
		}
		r := rule{}
		l, r.neg = strings.CutPrefix(l, "!")
		l, r.dir = strings.CutSuffix(l, "/")
		l = strings.TrimPrefix(l, `\`)
		if r.name = !strings.Contains(l, "/"); r.name { // it matches at each level
			r.glob = l
		} else {
			r.glob = path.Join(escapeGlob(base), strings.TrimPrefix(l, "/"))
		}
		first := r.glob
		if r.name {
			first = strings.TrimPrefix(first, "*")
		}
		r.plain = !strings.ContainsAny(first, `*?[{\\`)
		if !doublestar.ValidatePattern(r.glob) {
			return nil, fmt.Errorf("bad pattern %q", l)
		}
		rs = append(rs, r)
	}
	return rs, nil
}

func escapeGlob(s string) string {
	return strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`, "{", `\{`).Replace(s)
}

// match applies the rules to one path. As in Git, the last rule that matches decides.
func match(rs []rule, p string, isDir bool) bool {
	for i := len(rs) - 1; i >= 0; i-- {
		if r := &rs[i]; (!r.dir || isDir) && r.match(p) {
			return !r.neg
		}
	}
	return false
}

// covers tells if a file or one of its folders matches.
func covers(rs []rule, file string) bool {
	for i, c := range file {
		if c == '/' {
			if match(rs, file[:i], true) {
				return true
			}
		}
	}
	return match(rs, file, false)
}

// builtin stands before the `exclude` list of LocalConfig, so "!node_modules/" there brings the folder back.
var builtin = []string{"node_modules/", ".venv/", "__pycache__/"}

type lister struct {
	filter   func(string) bool
	x        *Index
	extra    []string // Scope.Add
	in, out  [][]rule // a file must match each list in `in`, and no list in `out`
	local    []rule   // builtin and the `exclude` list of LocalConfig
	max      int64
	wg       sync.WaitGroup
	slots    chan struct{}
	mu       sync.Mutex // for the fields below and the messages
	files    map[string]fileInfo
	tooLarge []string          // with the size
	folders  map[string]int    // folder -> its files, also those that are not in the index
	ignored  map[string]int    // folder or file that local leaves out -> number of files
	skips    map[string]string // folder -> the ignored folder that holds it, or ""
}

// do starts a task. On large repositories the disk check is most of the time of a question, so 8 tasks share it.
func (l *lister) do(f func()) {
	l.wg.Go(func() {
		l.slots <- struct{}{}
		defer func() { <-l.slots }()
		f()
	})
}

func (l *lister) log(format string, a ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.x.Log(format, a...)
}

// newLister reads the rules of LocalConfig, ConfigName and the flags.
func (x *Index) newLister(ctx context.Context) (*lister, error) {
	conf, flags, err := x.Scope(ctx)
	if err != nil {
		return nil, err
	}
	local, err := x.readLocal()
	if err != nil {
		return nil, err
	}
	l := &lister{x: x, extra: flags.Add, files: map[string]fileInfo{}, max: cmp.Or(conf.MaxSize, local.MaxSize), slots: make(chan struct{}, 8),
		folders: map[string]int{}, ignored: map[string]int{}, skips: map[string]string{".": ""}}
	if data := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(data) {
		if rel, err := filepath.Rel(x.Root, filepath.Join(data, "Trash")); err == nil && filepath.IsLocal(rel) && rel != "." {
			l.skips[filepath.ToSlash(rel)] = filepath.ToSlash(rel) + "/"
		}
	}
	if l.local, err = compile("", slices.Concat(builtin, local.Exclude)); err != nil {
		return nil, fmt.Errorf("%s: %w", LocalConfig, err)
	}
	// A name in an include list is a clear wish: -only .vscode needs an exception to the rule .*/
	wish := func(include []string) error {
		for _, p := range include {
			for d := strings.Trim(path.Clean(p), "/"); d != "." && d != ""; d = path.Dir(d) {
				if match(l.local, d, true) {
					rs, err := compile("", []string{"!" + d + "/"})
					if err != nil {
						return err
					}
					l.local = append(l.local, rs...)
				}
			}
		}
		return nil
	}
	if err := wish(slices.Concat(conf.Include, local.Include)); err != nil {
		return nil, err
	}
	own, err := compile("", slices.DeleteFunc(slices.Clone(local.Exclude), func(s string) bool { return !strings.HasPrefix(strings.TrimPrefix(s, "!"), "/") }))
	if err != nil {
		return nil, err
	}
	l.local = append(l.local, own...) // the choices of SetFolder are stronger than the team file
	if err := wish(flags.Include); err != nil {
		return nil, err
	}
	for _, s := range []Scope{conf, flags, {Include: local.Include}} {
		in, err := compile("", s.Include)
		if err != nil {
			return nil, err
		}
		out, err := compile("", s.Exclude)
		if err != nil {
			return nil, err
		}
		if len(in) > 0 {
			l.in = append(l.in, in)
		}
		l.out = append(l.out, out)
	}
	return l, nil
}

// list returns the files to index: all files that Git does not ignore, limited by the scope.
func (x *Index) list(ctx context.Context) (*lister, error) {
	return x.listMatching(ctx, nil)
}

func (x *Index) listMatching(ctx context.Context, filter func(string) bool) (*lister, error) {
	if x.only != nil {
		l := &lister{x: x, files: map[string]fileInfo{}, max: math.MaxInt64}
		x.stat(x.only, func(i int, st stat) { l.add(ctx, x.only[i], st) })
		return l, ctx.Err()
	}
	l, err := x.newLister(ctx)
	if err != nil {
		return nil, err
	}
	l.filter = filter
	l.do(func() { l.repo(ctx, "") })
	l.wg.Wait()
	// The user asked for these by name, so only the exclude lists and max-size are valid there.
	e := &lister{x: x, filter: filter, out: l.out, max: l.max, slots: l.slots, files: l.files, tooLarge: l.tooLarge,
		folders: map[string]int{}, skips: map[string]string{".": ""}}
	for _, p := range l.extra {
		if st, err := os.Stat(x.path(p)); err == nil && !st.IsDir() {
			x.stat([]string{p}, func(_ int, st stat) { e.add(ctx, p, st) })
		} else if err == nil { // after a change of the branch, it can be gone
			e.do(func() { e.walk(ctx, p, nil) })
		}
	}
	e.wg.Wait()
	slices.Sort(e.tooLarge)
	l.tooLarge = slices.Compact(e.tooLarge)
	return l, ctx.Err()
}

// TooLarge lists the files that are larger than max-size.
func (x *Index) TooLarge(ctx context.Context) (files []string, maxSize int64, err error) {
	if x.tree {
		x = x.disk()
	}
	l, err := x.list(ctx)
	if err != nil {
		return nil, 0, err
	}
	return l.tooLarge, l.max, nil
}

// MB prints a size in the unit of max-size.
func MB(n int64) string { return fmt.Sprintf("%.4g MB", float64(n)/(1<<20)) }

// stat is the part of fs.FileInfo that the index needs.
type stat struct {
	mode        fs.FileMode // the type only
	size, mtime int64
}

// stat calls each for all files that exist, from 8 goroutines. Files of one folder are together.
func (x *Index) stat(files []string, each func(i int, st stat)) {
	dirs := map[string][]int{}
	for i, f := range files {
		dirs[path.Dir(f)] = append(dirs[path.Dir(f)], i)
	}
	in := make(chan []int)
	var wg sync.WaitGroup
	for range min(8, len(files)) {
		wg.Go(func() {
			for part := range in {
				var all map[string]stat
				if len(part) > 1 {
					all = statDir(x.path(path.Dir(files[part[0]])))
				}
				for _, i := range part {
					st, ok := all[path.Base(files[i])]
					if !ok {
						info, err := os.Lstat(x.path(files[i]))
						if err != nil {
							continue // deleted, but still in the Git index
						}
						st = stat{info.Mode().Type(), info.Size(), info.ModTime().UnixNano()}
					}
					each(i, st)
				}
			}
		})
	}
	for _, d := range dirs {
		for part := range slices.Chunk(d, min(statPart, len(d))) {
			in <- part
		}
	}
	close(in)
	wg.Wait()
}

// A shared drive can carry metadata from any OS.
func systemFile(name string) bool {
	if id, ok := strings.CutPrefix(name, ".nfs"); ok {
		return len(id) >= 8 && strings.Trim(id, "0123456789abcdefABCDEF") == ""
	}
	return strings.HasPrefix(name, "._") || name == ".DS_Store" || name == ".directory" ||
		strings.HasPrefix(name, ".fuse_hidden") || strings.EqualFold(name, "desktop.ini") ||
		strings.EqualFold(name, "Thumbs.db") || strings.EqualFold(name, "ehthumbs.db") || strings.EqualFold(name, "ehthumbs_vista.db")
}

func trashDir(dir string) bool {
	name := path.Base(dir)
	switch name {
	case "__MACOSX", ".Trashes", ".Trash", ".AppleDouble", ".Spotlight-V100", ".fseventsd":
		return true
	case "Trash":
		return strings.HasSuffix("/"+dir, "/.local/share/Trash")
	}
	if uid, ok := strings.CutPrefix(name, ".Trash-"); ok {
		return uid != "" && strings.Trim(uid, "0123456789") == ""
	}
	return strings.EqualFold(name, "$Recycle.Bin") || strings.EqualFold(name, "System Volume Information")
}

// wants tells if the scope has the file.
func (l *lister) wants(rel string) bool {
	if strings.HasPrefix(rel, dirName+"/") || systemFile(path.Base(rel)) {
		return false
	}
	l.mu.Lock()
	l.folders[path.Dir(rel)]++
	by := l.skipDir(path.Dir(rel))
	if by == "" && match(l.local, rel, false) {
		by = rel
	}
	if by != "" {
		l.ignored[by]++
	}
	l.mu.Unlock()
	return by == "" && l.inScope(rel)
}

// skipDir returns the folder that LocalConfig leaves out and that is dir or holds dir. It needs l.mu.
func (l *lister) skipDir(dir string) string {
	by, ok := l.skips[dir]
	if !ok {
		if by = l.skipDir(path.Dir(dir)); by == "" && (trashDir(dir) || match(l.local, dir, true)) {
			by = dir + "/"
		}
		l.skips[dir] = by
	}
	return by
}

// inScope applies the include lists, ConfigName and the flags.
func (l *lister) inScope(rel string) bool {
	for _, rs := range l.in {
		if !covers(rs, rel) {
			return false
		}
	}
	for _, rs := range l.out {
		if covers(rs, rel) {
			return false
		}
	}
	return true
}

func (l *lister) add(ctx context.Context, rel string, st stat) {
	if st.mode.IsDir() { // a submodule, or a repository inside this one
		if main, _ := linked(l.x.path(rel)); main != "" && (sameFile(main, l.x.Root) || sameFile(main, first(linked(l.x.Root)))) { // a worktree has the same files again
			return
		}
		l.do(func() { l.repo(ctx, rel) })
	}
	if !st.mode.IsRegular() {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if st.size > l.max {
		l.tooLarge = append(l.tooLarge, fmt.Sprintf("%s (%s)", rel, MB(st.size)))
		return
	}
	l.files[rel] = fileInfo{path: rel, size: st.size, mtime: st.mtime}
}

// repo lists one folder. In a Git repository, Git decides what is ignored.
func (l *lister) repo(ctx context.Context, dir string) {
	root := l.x.path(dir)
	if !fileExists(filepath.Join(root, ".git")) {
		l.walk(ctx, dir, nil)
		return
	}
	args := []string{"-C", root, "ls-files", "-z", "-co", "--exclude-standard"}
	if l.filter != nil {
		args = append(args, "-t", "--stage") // keep gitlinks even when only their children match
	}
	out, err := exec.CommandContext(ctx, "git", args...).Output()
	if err != nil {
		l.log("git ls-files failed in %s (%v); reading the folders directly", root, err)
		l.walk(ctx, dir, nil)
		return
	}
	var files []string
	for f := range strings.SplitSeq(string(out), "\x00") {
		if l.filter != nil {
			if len(f) < 3 {
				continue
			}
			tag, meta := f[0], ""
			f = f[2:]
			if tag != '?' {
				meta, f, _ = strings.Cut(f, "\t")
			}
			if !strings.HasPrefix(meta, "160000 ") && !strings.HasSuffix(f, "/") && !l.filter(path.Join(dir, f)) {
				continue
			}
		}
		if f = path.Join(dir, f); f != dir && l.wants(f) {
			files = append(files, f)
		}
	}
	l.x.stat(files, func(i int, st stat) { l.add(ctx, files[i], st) })
}

var skipDirs = map[string]bool{".git": true, ".hg": true, ".svn": true, dirName: true}

// walk is for folders without Git. It reads the .gitignore files itself; rules come from the folders above.
func (l *lister) walk(ctx context.Context, dir string, rules []rule) {
	es, _ := os.ReadDir(l.x.path(dir)) // an unreadable folder must not stop the index
	if b, err := os.ReadFile(filepath.Join(l.x.path(dir), ".gitignore")); err == nil {
		more, err := compile(dir, strings.Split(string(b), "\n"))
		if err != nil {
			l.log("%s/.gitignore: %v", dir, err)
		}
		rules = append(slices.Clip(rules), more...)
	}
	var files []string
	for _, e := range es {
		rel := path.Join(dir, e.Name())
		if ctx.Err() != nil || match(rules, rel, e.IsDir()) || e.IsDir() && skipDirs[e.Name()] {
			continue
		}
		if e.IsDir() {
			l.mu.Lock()
			by := l.skipDir(rel)
			if by != "" {
				l.folders[rel], l.ignored[by] = 0, 0 // the number of files is not known
			}
			l.mu.Unlock()
			if by != "" {
				continue
			}
			l.do(func() { l.walk(ctx, rel, rules) })
		} else if (l.filter == nil || l.filter(rel)) && l.wants(rel) {
			files = append(files, rel)
		}
	}
	l.x.stat(files, func(i int, st stat) { l.add(ctx, files[i], st) })
}
