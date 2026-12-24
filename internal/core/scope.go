package core

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
)

// ConfigName is the optional configuration file in the root of a repository.
const ConfigName = ".shrewsrc"

// Scope says which files are in the index. Patterns have the format of .gitignore.
type Scope struct {
	Include []string `json:"include,omitempty"` // empty = all files
	Exclude []string `json:"exclude,omitempty"`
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

// readConfig reads lines such as `include src/`, `exclude *.gen.go` and `max-size 5MB`.
func readConfig(file string) (Scope, error) {
	s := Scope{MaxSize: maxFileSize}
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
			n, err := strconv.ParseFloat(strings.TrimSuffix(strings.ToUpper(val), "MB"), 64)
			if err != nil || n <= 0 {
				return s, fmt.Errorf("%s:%d: max-size needs a number of MB, such as 5MB", ConfigName, i+1)
			}
			s.MaxSize = int64(n * (1 << 20))
		default:
			return s, fmt.Errorf("%s:%d: unknown word %q; use include, exclude or max-size", ConfigName, i+1, key)
		}
	}
	return s, nil
}

// SetScope stores the choice of `shrews index -only -exclude`. An empty scope selects all files again.
func (x *Index) SetScope(ctx context.Context, s Scope) error {
	for i, p := range s.Include { // allow ./src and paths from the shell
		s.Include[i] = strings.TrimPrefix(filepath.ToSlash(p), "./")
	}
	if _, err := compile("", append(append([]string{}, s.Include...), s.Exclude...)); err != nil {
		return err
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
	if conf, err = readConfig(filepath.Join(x.Root, ConfigName)); err != nil {
		return conf, flags, err
	}
	var v string
	if x.db.QueryRowContext(ctx, "SELECT v FROM meta WHERE k='scope'").Scan(&v) == nil {
		err = json.Unmarshal([]byte(v), &flags)
	}
	return conf, flags, err
}

// note reminds the reader of an empty answer that the index does not hold all files.
func (x *Index) note(ctx context.Context) string {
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

type lister struct {
	x        *Index
	files    map[string]fileInfo
	in, out  [][]rule // a file must match each list in `in`, and no list in `out`
	max      int64
	tooLarge int
}

// list returns the files to index: all files that Git does not ignore, limited by the scope.
func (x *Index) list(ctx context.Context) (*lister, error) {
	conf, flags, err := x.Scope(ctx)
	if err != nil {
		return nil, err
	}
	l := &lister{x: x, files: map[string]fileInfo{}, max: conf.MaxSize}
	for _, s := range []Scope{conf, flags} {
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
	return l, l.repo(ctx, "")
}

func (l *lister) add(ctx context.Context, rel string) error {
	if strings.HasPrefix(rel, dirName+"/") {
		return nil
	}
	for _, rs := range l.in {
		if !covers(rs, rel) {
			return nil
		}
	}
	for _, rs := range l.out {
		if covers(rs, rel) {
			return nil
		}
	}
	st, err := os.Lstat(l.x.path(rel))
	if err != nil {
		return nil // deleted, but still in the Git index
	}
	if st.IsDir() { // a submodule, or a repository inside this one
		return l.repo(ctx, rel)
	}
	if st.Mode().IsRegular() {
		if st.Size() > l.max {
			l.tooLarge++
			return nil
		}
		l.files[rel] = fileInfo{path: rel, size: st.Size(), mtime: st.ModTime().UnixNano()}
	}
	return nil
}

// repo lists one folder. In a Git repository, Git decides what is ignored.
func (l *lister) repo(ctx context.Context, dir string) error {
	root := l.x.path(dir)
	if !fileExists(filepath.Join(root, ".git")) {
		return l.walk(ctx, dir)
	}
	out, err := exec.CommandContext(ctx, "git", "-C", root, "ls-files", "-z", "-co", "--exclude-standard").Output()
	if err != nil {
		l.x.Log("git ls-files failed in %s (%v); reading the folders directly", root, err)
		return l.walk(ctx, dir)
	}
	for f := range strings.SplitSeq(string(out), "\x00") {
		if f != "" {
			if err := l.add(ctx, path.Join(dir, f)); err != nil {
				return err
			}
		}
	}
	return nil
}

var skipDirs = map[string]bool{".git": true, ".hg": true, ".svn": true, dirName: true, "node_modules": true, ".venv": true, "__pycache__": true}

// walk is for folders without Git. It reads the .gitignore files itself.
func (l *lister) walk(ctx context.Context, dir string) error {
	inDir := map[string][]rule{} // rules of a folder and of the folders above it
	return filepath.WalkDir(l.x.path(dir), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // an unreadable folder must not stop the index
		}
		rel, err := filepath.Rel(l.x.Root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		rules := inDir[path.Dir(rel)]
		if match(rules, rel, d.IsDir()) || d.IsDir() && skipDirs[d.Name()] {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.IsDir() {
			return l.add(ctx, rel)
		}
		if f, err := os.Open(filepath.Join(p, ".gitignore")); err == nil {
			var lines []string
			for sc := bufio.NewScanner(f); sc.Scan(); {
				lines = append(lines, sc.Text())
			}
			_ = f.Close()
			if rel == "." {
				rel = ""
			}
			more, err := compile(rel, lines)
			if err != nil {
				l.x.Log("%s: %v", p, err)
			}
			rules = append(slices.Clip(rules), more...)
		}
		inDir[path.Clean(filepath.ToSlash(rel))] = rules
		return ctx.Err()
	})
}
