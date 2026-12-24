// Package core builds the index of a repository and answers questions from it.
package core

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite" // pure Go SQLite driver
)

const (
	dirName       = ".shrews"
	schemaVersion = 1
	maxFileSize   = 2 << 20
	// Above this number of changed files, a query rebuilds the text index too.
	maxOverlay = 500
)

// zok = 1: the Zoekt shards hold this version of the file. scip = 1: the SCIP data is for this version.
const schema = `
CREATE TABLE meta(k TEXT PRIMARY KEY, v TEXT);
CREATE TABLE file(id INTEGER PRIMARY KEY, path TEXT UNIQUE, lang TEXT, size INT, mtime INT, zok INT DEFAULT 0, scip INT DEFAULT 0, err TEXT DEFAULT '');
CREATE TABLE name(id INTEGER PRIMARY KEY, text TEXT UNIQUE);
CREATE TABLE def(id INTEGER PRIMARY KEY, file INT, name TEXT, parent TEXT, kind TEXT, doc INT, line INT, end INT, sig TEXT);
CREATE TABLE ref(name INT, file INT, def INT, call INT, lines TEXT);
CREATE VIRTUAL TABLE ft USING fts5(name, path, body, content='', contentless_delete=1, tokenize='porter');
CREATE TABLE sym(id INTEGER PRIMARY KEY, symbol TEXT UNIQUE, name TEXT, path TEXT DEFAULT '', line INT DEFAULT 0);
CREATE TABLE occ(sym INT, file INT, def INT, line INT);
`

// indexes are apart from the tables, because the first build is faster when it adds them at the end.
var indexes = map[string]string{
	"def_name": "def(name)",
	"def_file": "def(file)",
	"ref_name": "ref(name)",
	"ref_file": "ref(file)",
	"ref_def":  "ref(def) WHERE def > 0",
	"sym_name": "sym(name)",
	"occ_sym":  "occ(sym)",
	"occ_file": "occ(file)",
	"occ_def":  "occ(def) WHERE def > 0",
}

func addIndexes(tx *sql.Tx) error {
	for name, on := range indexes {
		if _, err := tx.Exec("CREATE INDEX " + name + " ON " + on); err != nil {
			return err
		}
	}
	return nil
}

// Index is an open index of one repository.
type Index struct {
	Root string
	Log  func(format string, a ...any) // progress messages; never part of an answer
	db   *sql.DB
	mu   sync.Mutex
	g    *graph
}

// FindRoot goes up from dir to the closest folder with an index or a Git repository.
func FindRoot(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if abs, err = filepath.EvalSymlinks(abs); err != nil {
		return "", err
	}
	for d := abs; ; d = filepath.Dir(d) {
		for _, m := range []string{dirName, ".git"} {
			if _, err := os.Stat(filepath.Join(d, m)); err == nil {
				return d, nil
			}
		}
		if d == filepath.Dir(d) {
			return abs, nil
		}
	}
}

// Open opens the index of root. It makes an empty one when there is none or when the format is old.
func Open(root string) (*Index, error) {
	dir := filepath.Join(root, dirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	// The folder ignores itself, so the user does not have to change .gitignore.
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("*\n"), 0o644); err != nil {
		return nil, err
	}
	x := &Index{Root: root, Log: func(string, ...any) {}}
	dsn := "file:" + filepath.ToSlash(filepath.Join(dir, "index.db")) +
		"?_txlock=immediate&_pragma=busy_timeout(60000)&_pragma=journal_mode(WAL)&_pragma=synchronous(OFF)&_pragma=cache_size(-65536)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	x.db = db
	return x, x.migrate()
}

func (x *Index) migrate() error {
	tx, err := x.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no effect after a commit
	var v int
	if err := tx.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	if v == schemaVersion {
		return nil
	}
	if v != 0 {
		return fmt.Errorf("the index format is v%d, this program needs v%d: delete %s and run `shrews index`", v, schemaVersion, filepath.Join(x.Root, dirName))
	}
	if _, err := tx.Exec(schema + fmt.Sprintf("PRAGMA user_version=%d;", schemaVersion)); err != nil {
		return err
	}
	if err := addIndexes(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Close closes the index.
func (x *Index) Close() error { return x.db.Close() }

func (x *Index) path(rel string) string { return filepath.Join(x.Root, filepath.FromSlash(rel)) }

type fileInfo struct {
	id          int64
	path        string
	size, mtime int64
}

var skipDirs = map[string]bool{".git": true, dirName: true, "node_modules": true, "target": true, "dist": true, "build": true, ".venv": true, "venv": true, "__pycache__": true, ".idea": true}

// list returns the source files. In a Git repository, Git decides what is ignored.
func (x *Index) list(ctx context.Context) (map[string]fileInfo, error) {
	files := map[string]fileInfo{}
	add := func(rel string) {
		if strings.HasPrefix(rel, dirName+"/") {
			return
		}
		if st, err := os.Lstat(x.path(rel)); err == nil && st.Mode().IsRegular() && st.Size() <= maxFileSize {
			files[rel] = fileInfo{path: rel, size: st.Size(), mtime: st.ModTime().UnixNano()}
		}
	}
	if _, err := os.Stat(filepath.Join(x.Root, ".git")); err == nil {
		out, err := exec.CommandContext(ctx, "git", "-C", x.Root, "ls-files", "-z", "-co", "--exclude-standard").Output()
		if err == nil {
			for _, f := range strings.Split(string(out), "\x00") {
				if f != "" {
					add(f)
				}
			}
			return files, nil
		}
		x.Log("git ls-files failed (%v); reading the folders directly", err)
	}
	err := filepath.WalkDir(x.Root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // an unreadable folder must not stop the index
		}
		if d.IsDir() {
			if p != x.Root && skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return ctx.Err()
		}
		rel, err := filepath.Rel(x.Root, p)
		if err == nil {
			add(filepath.ToSlash(rel))
		}
		return err
	})
	return files, err
}

type parsed struct {
	fileInfo
	lang  string
	defs  []Def
	refs  []Ref
	text  [][3]string // name, path and body words of each definition
	lines []string    // line list of each reference
	err   error
}

// read parses a file and prepares its rows, so that the one writer has little to do.
func (x *Index) read(f fileInfo) *parsed {
	p := &parsed{fileInfo: f}
	src, err := os.ReadFile(x.path(f.path))
	if p.err = err; err != nil || len(src) == 0 || isBinary(src) {
		return p
	}
	if p.lang = langOf(f.path, src); p.lang != "" {
		p.defs, p.refs, p.err = parse(p.lang, src)
	}
	if len(p.defs) == 0 {
		// Documents and unsupported languages: the file is one block for `find`.
		n := bytes.Count(src, []byte("\n")) + 1
		p.defs = []Def{{Name: filepath.Base(p.path), Kind: "file", Doc: 1, Line: 1, End: n, endByte: len(src), Sig: firstText(src)}}
	}
	dir := split(p.path)
	for _, d := range p.defs {
		p.text = append(p.text, [3]string{split(d.Name + " " + d.Parent), dir, split(blockText(src, d))})
	}
	var b strings.Builder
	for _, r := range p.refs {
		b.Reset()
		for i, l := range r.Lines {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(strconv.Itoa(l))
		}
		p.lines = append(p.lines, b.String())
	}
	return p
}

// Stats tells what an update did.
type Stats struct{ Files, Updated, Removed, Failed int }

// Update makes the symbol data current. With full = true it also rebuilds the text index.
func (x *Index) Update(ctx context.Context, full bool) (st Stats, err error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	disk, err := x.list(ctx)
	if err != nil {
		return st, err
	}
	st.Files = len(disk)
	var gone []int64
	todo := disk
	rows, err := x.db.QueryContext(ctx, "SELECT id, path, size, mtime FROM file")
	if err != nil {
		return st, err
	}
	first := true
	for rows.Next() {
		var f fileInfo
		if err := rows.Scan(&f.id, &f.path, &f.size, &f.mtime); err != nil {
			return st, err
		}
		if first {
			first, todo = false, make(map[string]fileInfo, len(disk))
			for k, v := range disk {
				todo[k] = v
			}
		}
		now, ok := disk[f.path]
		switch {
		case !ok:
			gone = append(gone, f.id)
		case now.size == f.size && now.mtime == f.mtime:
			delete(todo, f.path)
		default:
			gone = append(gone, f.id)
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return st, err
	}
	st.Updated = len(todo)
	st.Removed = len(gone)
	if len(todo)+len(gone) > 0 {
		if len(todo) > maxOverlay {
			x.Log("indexing %d files in %s", len(todo), x.Root)
		}
		if st.Failed, err = x.apply(ctx, todo, gone); err != nil {
			return st, err
		}
		x.g = nil
	}
	var stale int
	if err := x.db.QueryRowContext(ctx, "SELECT count(*) FROM file WHERE zok=0").Scan(&stale); err != nil {
		return st, err
	}
	if stale > maxOverlay || full && (stale > 0 || len(gone) > 0) {
		err = x.buildText(ctx)
	}
	return st, err
}

// apply parses files in parallel and writes them in one transaction.
func (x *Index) apply(ctx context.Context, todo map[string]fileInfo, gone []int64) (failed int, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	in, out := make(chan fileInfo), make(chan *parsed, 256)
	go func() {
		defer close(in)
		for _, f := range todo {
			select {
			case in <- f:
			case <-ctx.Done():
				return
			}
		}
	}()
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for f := range in {
				p := x.read(f)
				select {
				case out <- p:
				case <-ctx.Done():
					return
				}
			}
		})
	}
	go func() { wg.Wait(); close(out) }()

	tx, err := x.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() //nolint:errcheck // no effect after a commit
	var old int
	if err := tx.QueryRow("SELECT count(*) FROM file").Scan(&old); err != nil {
		return 0, err
	}
	if old == 0 {
		for name := range indexes {
			if _, err := tx.Exec("DROP INDEX " + name); err != nil {
				return 0, err
			}
		}
	}
	w, err := newWriter(tx)
	if err != nil {
		return 0, err
	}
	for _, id := range gone {
		if err := w.remove(id); err != nil {
			return 0, err
		}
	}
	for p := range out {
		if errors.Is(p.err, fs.ErrNotExist) {
			continue // deleted after we listed it
		}
		if p.err != nil {
			failed++
		}
		if err := w.add(p); err != nil {
			return 0, fmt.Errorf("%s: %w", p.path, err)
		}
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if old == 0 {
		if err := addIndexes(tx); err != nil {
			return 0, err
		}
	}
	if _, err := tx.Exec("INSERT INTO meta VALUES('gen',1) ON CONFLICT(k) DO UPDATE SET v=v+1"); err != nil {
		return 0, err
	}
	return failed, tx.Commit()
}

type writer struct {
	tx                                         *sql.Tx
	file, def, ref, ft, name, nameID, idByPath *sql.Stmt
	names                                      map[string]int64
}

func newWriter(tx *sql.Tx) (*writer, error) {
	w := &writer{tx: tx, names: map[string]int64{}}
	for _, s := range []struct {
		p **sql.Stmt
		q string
	}{
		{&w.file, "INSERT INTO file(path,lang,size,mtime,err) VALUES(?,?,?,?,?)"},
		{&w.def, "INSERT INTO def(file,name,parent,kind,doc,line,end,sig) VALUES(?,?,?,?,?,?,?,?)"},
		{&w.ref, "INSERT INTO ref VALUES(?,?,?,?,?)"},
		{&w.ft, "INSERT INTO ft(rowid,name,path,body) VALUES(?,?,?,?)"},
		{&w.name, "INSERT INTO name(text) VALUES(?) ON CONFLICT DO NOTHING"},
		{&w.nameID, "SELECT id FROM name WHERE text=?"},
		{&w.idByPath, "SELECT id FROM file WHERE path=?"},
	} {
		st, err := tx.Prepare(s.q)
		if err != nil {
			return nil, err
		}
		*s.p = st
	}
	return w, nil
}

func (w *writer) remove(id int64) error {
	for _, q := range []string{
		"DELETE FROM ft WHERE rowid IN (SELECT id FROM def WHERE file=?)", "DELETE FROM def WHERE file=?",
		"DELETE FROM ref WHERE file=?", "DELETE FROM occ WHERE file=?", "DELETE FROM file WHERE id=?",
	} {
		if _, err := w.tx.Exec(q, id); err != nil {
			return err
		}
	}
	return nil
}

func (w *writer) add(p *parsed) error {
	// A second process can have indexed the same change while we waited for the lock.
	var old int64
	if w.idByPath.QueryRow(p.path).Scan(&old) == nil {
		if err := w.remove(old); err != nil {
			return err
		}
	}
	msg := ""
	if p.err != nil {
		msg = p.err.Error()
	}
	r, err := w.file.Exec(p.path, p.lang, p.size, p.mtime, msg)
	if err != nil {
		return err
	}
	file, _ := r.LastInsertId()
	ids := make([]int64, len(p.defs))
	for i, d := range p.defs {
		r, err := w.def.Exec(file, d.Name, d.Parent, d.Kind, d.Doc, d.Line, d.End, d.Sig)
		if err != nil {
			return err
		}
		ids[i], _ = r.LastInsertId()
		if _, err := w.ft.Exec(ids[i], p.text[i][0], p.text[i][1], p.text[i][2]); err != nil {
			return err
		}
	}
	for i, f := range p.refs {
		name, err := w.intern(f.Name)
		if err != nil {
			return err
		}
		var def int64
		if f.Def >= 0 {
			def = ids[f.Def]
		}
		if _, err := w.ref.Exec(name, file, def, f.Call, p.lines[i]); err != nil {
			return err
		}
	}
	return nil
}

func (w *writer) intern(s string) (int64, error) {
	if id, ok := w.names[s]; ok {
		return id, nil
	}
	if _, err := w.name.Exec(s); err != nil {
		return 0, err
	}
	var id int64
	if err := w.nameID.QueryRow(s).Scan(&id); err != nil {
		return 0, err
	}
	w.names[s] = id
	return id, nil
}

// blockText is the comment above the definition plus the first part of its text.
func blockText(src []byte, d Def) string {
	from := d.startByte
	for n := d.Line - d.Doc; n >= 0 && from > 0; from-- {
		if src[from-1] == '\n' {
			if n--; n < 0 {
				break
			}
		}
	}
	return string(src[from:min(d.endByte, from+4000)])
}

func firstText(src []byte) string {
	for l := range strings.Lines(string(src[:min(len(src), 2000)])) {
		if l = strings.Trim(l, " \t\r\n#=-/*<>!"); len(l) > 3 {
			return clip(l, false)
		}
	}
	return ""
}

func isBinary(b []byte) bool { return bytes.IndexByte(b[:min(len(b), 8000)], 0) >= 0 }

var wordRE = regexp.MustCompile(`\p{Lu}+[\p{Ll}\d]*|[\p{Ll}\d]+|\p{Lo}+`)

// split breaks identifiers into words: parseHTTPRequest -> parse http request.
func split(s string) string {
	var b strings.Builder
	for _, w := range wordRE.FindAllString(s, -1) {
		// "HTTPRequest" matches as one word; the last capital starts the next word.
		if i := strings.IndexFunc(w, func(r rune) bool { return r >= 'a' && r <= 'z' }); i > 1 {
			b.WriteString(strings.ToLower(w[:i-1]) + " ")
			w = w[i-1:]
		}
		b.WriteString(strings.ToLower(w) + " ")
	}
	return b.String()
}

// Status is a summary of the index.
func (x *Index) Status(ctx context.Context) (string, error) {
	var files, defs, refs, syms, exact, live, bad int
	err := x.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM file),(SELECT count(*) FROM def WHERE kind<>'file'),(SELECT count(*) FROM ref),
		(SELECT count(*) FROM sym),(SELECT count(*) FROM file WHERE scip=1),(SELECT count(*) FROM file WHERE zok=0),(SELECT count(*) FROM file WHERE err<>'')`).
		Scan(&files, &defs, &refs, &syms, &exact, &live, &bad)
	if err != nil {
		return "", err
	}
	var size int64
	_ = filepath.WalkDir(filepath.Join(x.Root, dirName), func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if i, err := d.Info(); err == nil {
				size += i.Size()
			}
		}
		return nil
	})
	s := fmt.Sprintf("root %s\nfiles %d, definitions %d, reference groups %d\nSCIP: %d files, %d symbols\nchanged since the text index: %d files (searched live)\nparse failures: %d files (text search only)\nindex size %.1f MB\n",
		x.Root, files, defs, refs, exact, syms, live, bad, float64(size)/1e6)
	rows, err := x.db.QueryContext(ctx, "SELECT lang, count(*) FROM file WHERE lang<>'' GROUP BY 1 ORDER BY 2 DESC")
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var l string
		var n int
		if err := rows.Scan(&l, &n); err != nil {
			return "", err
		}
		s += fmt.Sprintf("  %s %d\n", l, n)
	}
	return s, rows.Err()
}

func since(t time.Time) string { return time.Since(t).Round(time.Millisecond).String() }
