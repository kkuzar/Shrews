package core

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/scip-code/scip/bindings/go/scip"
)

// Indexer is an external program that writes a SCIP index.
type Indexer struct {
	Name    string
	Langs   []string
	Needs   string // a file that must be in the root
	Args    func(out string) []string
	Install string
}

// Indexers are the programs that `shrews scip` can start. All other SCIP files can be imported.
var Indexers = []Indexer{
	{"scip-go", []string{"go"}, "go.mod", func(o string) []string { return []string{"index", "--output", o} }, "go install github.com/scip-code/scip-go/cmd/scip-go@latest"},
	{"scip-typescript", []string{"typescript", "tsx"}, "tsconfig.json", func(o string) []string { return []string{"index", "--output", o} }, "npm install -g @sourcegraph/scip-typescript"},
	{"scip-python", []string{"python"}, "", func(o string) []string {
		return []string{"index", ".", "--project-name", "project", "--project-version", "0", "--output", o}
	}, "npm install -g @sourcegraph/scip-python"},
	{"rust-analyzer", []string{"rust"}, "Cargo.toml", func(o string) []string { return []string{"scip", ".", "--output", o} }, "rustup component add rust-analyzer"},
	{"scip-clang", []string{"c", "cpp"}, "compile_commands.json", func(o string) []string {
		return []string{"--compdb-path=compile_commands.json", "--index-output-path=" + o}
	}, "https://github.com/sourcegraph/scip-clang/releases"},
}

// RunIndexers starts each installed indexer that fits the repository, then imports the results.
// The indexers can run build tools of the project, so this is never automatic.
func (x *Index) RunIndexers(ctx context.Context) error {
	if x.base != nil {
		return x.notHere("scip")
	}
	dir := filepath.Join(x.dir, "scip")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, in := range Indexers {
		var n int
		for _, l := range in.Langs {
			var c int
			if err := x.db.QueryRowContext(ctx, "SELECT count(*) FROM file WHERE lang=?", l).Scan(&c); err != nil {
				return err
			}
			n += c
		}
		if n == 0 {
			continue
		}
		if _, err := os.Stat(filepath.Join(x.Root, in.Needs)); err != nil {
			x.Log("%s: skipped, there is no %s in the root", in.Name, in.Needs)
			continue
		}
		bin, err := exec.LookPath(in.Name)
		if err != nil {
			x.Log("%s: not installed (%d files). Install: %s", in.Name, n, in.Install)
			continue
		}
		x.Log("%s: running for %d files", in.Name, n)
		out := filepath.Join(dir, in.Name+".scip")
		tmp := fmt.Sprintf("%s.%d.tmp", out, os.Getpid())
		cmd := exec.CommandContext(ctx, bin, in.Args(tmp)...)
		cmd.Dir = x.Root
		if msg, err := cmd.CombinedOutput(); err != nil {
			x.Log("%s failed: %v\n%s", in.Name, err, tail(string(msg), 1500))
			continue
		}
		if err := os.Rename(tmp, out); err != nil {
			return err
		}
	}
	found := listDir(dir, "*.scip")
	if root := filepath.Join(x.Root, "index.scip"); fileExists(root) {
		found = append(found, root)
	}
	if len(found) == 0 {
		return fmt.Errorf("no SCIP data. Answers stay [syntax]. Install an indexer from the list above, or put index.scip in %s", x.Root)
	}
	return x.ImportSCIP(ctx, found...)
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func tail(s string, n int) string { return s[max(0, len(s)-n):] }

// ImportSCIP replaces the exact data with the content of SCIP files.
// It skips documents that do not fit the files on the disk: their line numbers are wrong.
func (x *Index) ImportSCIP(ctx context.Context, paths ...string) (err error) {
	if x.base != nil {
		return x.notHere("scip")
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	im, start := &importer{syms: map[string]int64{}, done: map[int64]bool{}}, time.Now()
	defer func() { x.record("scip", event{Files: len(im.done), Skipped: im.skipped}, start, err) }()
	unlock, err := x.lock(ctx, true)
	if err != nil {
		return err
	}
	defer unlock()
	tx, err := x.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no effect after a commit
	if _, err := tx.Exec("DELETE FROM occ; DELETE FROM sym; UPDATE file SET scip=0; INSERT INTO meta VALUES('gen',1) ON CONFLICT(k) DO UPDATE SET v=v+1"); err != nil {
		return err
	}
	im.tx = tx
	for _, p := range paths {
		if err := im.file(ctx, x, p); err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	x.Log("SCIP: %d files, %d symbols, %d stale or unknown files skipped", len(im.done), len(im.syms), im.skipped)
	return nil
}

type importer struct {
	tx      *sql.Tx
	syms    map[string]int64
	done    map[int64]bool
	skipped int
}

type span struct {
	id        int64
	line, end int
}

func (im *importer) file(ctx context.Context, x *Index, p string) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	prefix := "" // the indexer can run in a parent folder or a subfolder of the repository
	v := scip.IndexVisitor{
		VisitMetadata: func(_ context.Context, m *scip.Metadata) error {
			if r := strings.TrimPrefix(m.ProjectRoot, "file://"); r != "" {
				if r, err := filepath.EvalSymlinks(r); err == nil {
					if rel, err := filepath.Rel(x.Root, r); err == nil && !strings.HasPrefix(rel, "..") && rel != "." {
						prefix = filepath.ToSlash(rel) + "/"
					}
				}
			}
			return nil
		},
		VisitDocument: func(ctx context.Context, d *scip.Document) error {
			return im.document(ctx, x, prefix+filepath.ToSlash(d.RelativePath), d)
		},
	}
	return v.ParseStreaming(ctx, f)
}

func (im *importer) document(ctx context.Context, x *Index, path string, d *scip.Document) error {
	var file, sum int64
	if im.tx.QueryRowContext(ctx, "SELECT id, hash FROM file WHERE path=?", path).Scan(&file, &sum) != nil || im.done[file] {
		im.skipped++
		return nil
	}
	src, err := os.ReadFile(x.path(path))
	if err != nil || hash(src) != sum || !fits(src, d) {
		im.skipped++
		return nil
	}
	end, more := 0, false
	for _, o := range d.Occurrences {
		if r, ok := o.SourceRange(); ok && r.IsSingleLine() {
			end = max(end, int(r.Start.Line)+1)
		}
	}
	if end == 0 { // no usable data: the file keeps its syntax answers
		im.skipped++
		return nil
	}
	// New code at the end moves no name. The syntax tree shows it: there, names of the repository are used after the last name of d.
	known := func(name string) (ok bool) {
		_ = im.tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM def WHERE name=?)", name).Scan(&ok)
		return ok
	}
	rest := bytes.SplitAfterN(src, []byte("\n"), end+1) // to parse is slow, and most files have no such word there
	if words := strings.FieldsFunc(string(rest[len(rest)-1]), func(r rune) bool { return r < utf8.RuneSelf && !isWord(byte(r)) && r != '$' }); len(rest) > end && slices.ContainsFunc(words, known) {
		_, refs, _ := parse(langOf(path, src), src)
		more = slices.ContainsFunc(refs, func(r Ref) bool { return slices.Max(r.Lines) > end && known(r.Name) })
	}
	if more {
		im.skipped++
		return nil
	}
	im.done[file] = true
	defs, err := spans(ctx, im.tx, file)
	if err != nil {
		return err
	}
	type key struct {
		sym  int64
		line int
	}
	seen := map[key]bool{}
	for _, o := range d.Occurrences {
		if o.Symbol == "" || scip.IsLocalSymbol(o.Symbol) {
			continue
		}
		r, ok := o.SourceRange()
		if !ok {
			continue
		}
		sym, err := im.symbol(o.Symbol)
		if err != nil {
			return err
		}
		line := int(r.Start.Line) + 1
		if scip.SymbolRole_Definition.Matches(o) {
			if _, err := im.tx.Exec("UPDATE sym SET path=?, line=? WHERE id=?", path, line, sym); err != nil {
				return err
			}
			continue
		}
		if k := (key{sym, line}); !seen[k] {
			seen[k] = true
			if _, err := im.tx.Exec("INSERT INTO occ VALUES(?,?,?,?)", sym, file, inner(defs, line), line); err != nil {
				return err
			}
		}
	}
	_, err = im.tx.Exec("UPDATE file SET scip=1 WHERE id=?", file)
	return err
}

// fits reports if each name in d is a whole word in src. After an edit that moves lines, some are not.
// The text cannot be compared with the name: they differ for macros, operators, aliases and packages.
func fits(src []byte, d *scip.Document) bool {
	lines := bytes.Split(src, []byte("\n"))
	for _, o := range d.Occurrences {
		r, ok := o.SourceRange()
		if !ok || !r.IsSingleLine() || r.Start == r.End || o.Symbol == "" || scip.IsLocalSymbol(o.Symbol) || strings.Contains(o.Symbol, `operator""`) {
			continue
		}
		n, a, b := int(r.Start.Line), int(r.Start.Character), int(r.End.Character)
		if n < 0 || n >= len(lines) || a < 0 || b < a {
			return false
		}
		l := lines[n]
		if slices.ContainsFunc(l[:min(b, len(l))], func(c byte) bool { return c >= utf8.RuneSelf }) {
			continue // the unit of the columns is not always known
		}
		if b > len(l) || len(bytes.TrimSpace(l[a:b])) < b-a || inWord(l, a) || inWord(l, b) {
			return false
		}
	}
	return true
}

// inWord reports if column i is inside a word.
func inWord(l []byte, i int) bool {
	return i > 0 && i < len(l) && isWord(l[i-1]) && isWord(l[i])
}

func isWord(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c|0x20 >= 'a' && c|0x20 <= 'z'
}

func (im *importer) symbol(s string) (int64, error) {
	if id, ok := im.syms[s]; ok {
		return id, nil
	}
	name, parent := s, ""
	if p, err := scip.ParseSymbol(s); err == nil && len(p.Descriptors) > 0 {
		n := len(p.Descriptors) - 1
		if name = p.Descriptors[n].Name; n > 0 && p.Descriptors[n-1].Suffix == scip.Descriptor_Type {
			parent = p.Descriptors[n-1].Name
		}
	}
	r, err := im.tx.Exec("INSERT INTO sym(symbol,name,parent) VALUES(?,?,?)", s, name, parent)
	if err != nil {
		return 0, err
	}
	im.syms[s], err = r.LastInsertId()
	return im.syms[s], err
}

type querier interface {
	QueryContext(ctx context.Context, q string, a ...any) (*sql.Rows, error)
}

func spans(ctx context.Context, q querier, file int64) ([]span, error) {
	rows, err := q.QueryContext(ctx, "SELECT id, line, end FROM def WHERE file=? AND kind<>'file' ORDER BY line, end DESC", file)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []span
	for rows.Next() {
		var s span
		if err := rows.Scan(&s.id, &s.line, &s.end); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// inner returns the innermost definition that holds the line, or 0.
func inner(defs []span, line int) int64 {
	i, _ := slices.BinarySearchFunc(defs, line+1, func(s span, l int) int { return s.line - l })
	for i--; i >= 0; i-- {
		if defs[i].end >= line {
			return defs[i].id
		}
	}
	return 0
}
