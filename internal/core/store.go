// Package core builds the index of a repository and answers questions from it.
package core

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sourcegraph/zoekt/index"
	"modernc.org/sqlite" // pure Go SQLite driver
	sqlite3 "modernc.org/sqlite/lib"
)

const (
	dirName       = ".shrews"
	schemaVersion = 1
	maxFileSize   = 2 << 20
	// Above this number of changed files, a query rebuilds the text index too.
	maxOverlay = 500
)

// def.id is never used twice, so an old id cannot show a different definition.
// sym.stale = 1: the file that defines the symbol changed after the SCIP run.
// zok = 1: the Zoekt shards hold this version of the file. scip = 1: the SCIP data is for this version.
const schema = `
CREATE TABLE meta(k TEXT PRIMARY KEY, v TEXT);
CREATE TABLE file(id INTEGER PRIMARY KEY, path TEXT UNIQUE, lang TEXT, size INT, mtime INT, hash INT, zok INT DEFAULT 0, scip INT DEFAULT 0, err TEXT DEFAULT '');
CREATE TABLE name(id INTEGER PRIMARY KEY, text TEXT UNIQUE);
CREATE TABLE def(id INTEGER PRIMARY KEY AUTOINCREMENT, file INT, name TEXT, parent TEXT, kind TEXT, doc INT, line INT, end INT, sig TEXT);
CREATE TABLE ref(name INT, file INT, def INT, call INT, lines TEXT);
CREATE VIRTUAL TABLE ft USING fts5(name, path, body, content='', contentless_delete=1, tokenize='porter');
CREATE TABLE sym(id INTEGER PRIMARY KEY, symbol TEXT UNIQUE, name TEXT, parent TEXT, path TEXT DEFAULT '', line INT DEFAULT 0, stale INT DEFAULT 0);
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
	"sym_path": "sym(path)",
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
	Root    string
	Version string                        // of the program, for the log
	Log     func(format string, a ...any) // progress messages; never part of an answer. Several goroutines call it
	Live    func(State)                   // shows the progress on a terminal, N = 0 at the end; nil = it goes to Log
	db      *sql.DB
	mu      sync.Mutex
	g       *graph
	folders map[string]int // see lister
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
	var err error
	if local := filepath.Join(root, LocalConfig); !fileExists(local) {
		if err := os.WriteFile(local, []byte(defaultConfig), 0o644); err != nil {
			return nil, err
		}
	}
	if x.db, err = openDB(filepath.Join(dir, "index.db"), "busy_timeout(60000)", "page_size(32768)", "journal_mode(WAL)", "synchronous(OFF)", "cache_size(-65536)"); err != nil {
		return nil, err
	}
	if err := x.migrate(); err != nil {
		return nil, errors.Join(err, x.db.Close())
	}
	return x, nil
}

func openDB(file string, pragmas ...string) (*sql.DB, error) {
	p := filepath.ToSlash(file)
	if p[0] != '/' { // C:/...
		p = "/" + p
	}
	u := url.URL{Scheme: "file", Path: p, RawQuery: url.Values{"_txlock": {"immediate"}, "_pragma": pragmas}.Encode()}
	return sql.Open("sqlite", u.String()) // the URL escapes characters such as # and ?
}

func (x *Index) migrate() error {
	var v int
	if err := x.db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	if v == schemaVersion { // the usual case needs no write lock
		return nil
	}
	tx, err := x.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no effect after a commit
	if err := tx.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	if v == schemaVersion {
		return nil
	}
	if v != 0 {
		return fmt.Errorf("the index has format %d, this program needs format %d: delete the folder %s and run `shrews index`", v, schemaVersion, filepath.Join(x.Root, dirName))
	}
	if _, err := tx.Exec(schema + fmt.Sprintf("PRAGMA user_version=%d;", schemaVersion)); err != nil {
		return err
	}
	if err := addIndexes(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// lock lets only one process write the index. Questions on current files do not need it.
// With wait = false it fails immediately when another process has the lock.
func (x *Index) lock(ctx context.Context, wait bool) (unlock func(), err error) {
	timeout := "busy_timeout(200)"
	if !wait {
		timeout = "busy_timeout(0)"
	}
	db, err := openDB(filepath.Join(x.Root, dirName, "lock.db"), timeout)
	if err != nil {
		return nil, err
	}
	for told := false; ; told = true {
		tx, err := db.BeginTx(context.WithoutCancel(ctx), nil) // a stop of ctx must not free the lock before the update ends
		if err == nil {
			if wait {
				_ = os.Remove(x.progressFile()) // from a process that died
			}
			return func() { _ = tx.Rollback(); _ = db.Close() }, nil
		}
		var busy *sqlite.Error
		if !wait || ctx.Err() != nil || !errors.As(err, &busy) || busy.Code()&0xff != sqlite3.SQLITE_BUSY {
			return nil, errors.Join(err, db.Close())
		}
		if !told {
			x.Log("another shrews process updates the index; waiting. `shrews status` shows its progress")
		}
		select {
		case <-ctx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Clean deletes the index folder of root: all indexes, the SCIP data and the log. It tells if there was one.
// The settings of the user stay.
func Clean(root string) (bool, error) {
	dir := filepath.Join(root, dirName)
	content := func() (names []string) {
		for _, p := range listDir(dir, "*") {
			if n := filepath.Base(p); n != ".gitignore" && n != "no-gitignore" && n != filepath.Base(LocalConfig) {
				names = append(names, p)
			}
		}
		return names
	}
	if len(content()) == 0 {
		return false, nil
	}
	unlock, err := (&Index{Root: root}).lock(context.Background(), false)
	var busy *sqlite.Error
	if errors.As(err, &busy) && busy.Code()&0xff == sqlite3.SQLITE_BUSY {
		return true, errors.New("another shrews process updates the index; stop it first")
	}
	if err == nil { // a damaged lock file must not stop the deletion
		unlock() // Windows does not delete open files
	}
	err = nil
	for _, p := range content() {
		err = firstErr(err, os.RemoveAll(p))
	}
	return true, err
}

// Close closes the index.
func (x *Index) Close() error {
	x.mu.Lock() // an update that was told to stop can still run
	defer x.mu.Unlock()
	return x.db.Close()
}

func (x *Index) path(rel string) string { return filepath.Join(x.Root, filepath.FromSlash(rel)) }

type fileInfo struct {
	id          int64
	path        string
	size, mtime int64
	hash        int64 // of the content
	zok         bool  // the text shards hold this version
}

type parsed struct {
	fileInfo
	lang  string
	defs  []Def
	refs  []Ref
	text  [][3]string // name, path and body words of each definition
	lines []string    // line list of each reference
	err   error
	doc   *index.Document
}

const binaryPart = 8000 // a file with a 0 in this part is binary, as in Git

// readSource reads a file, but only the first part of a binary file. size can be old.
func readSource(name string, size int64) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b := make([]byte, size+1) // one more, to see the end
	n, err := io.ReadFull(f, b[:min(len(b), binaryPart)])
	if err == nil && isBinary(b[:n]) {
		return b[:n], nil
	}
	if err == nil {
		var m int
		m, err = io.ReadFull(f, b[n:])
		n += m
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return b[:n], nil
	}
	if err != nil {
		return nil, err
	}
	rest, err := io.ReadAll(f) // the file is larger now
	return append(b, rest...), err
}

// read parses a file and prepares its rows, so that the one writer has little to do.
// With keep = true, it also prepares the document for the text index.
func (x *Index) read(f fileInfo, keep bool) *parsed {
	p := &parsed{fileInfo: f}
	src, err := readSource(x.path(f.path), f.size)
	if err != nil {
		p.err = fmt.Errorf(readError+"%w", err)
		return p
	}
	p.hash = hash(src)
	if keep {
		p.doc = &index.Document{Name: f.path, Content: src}
		index.DetermineLanguageIfUnknown(p.doc) // a slow step of index.Builder.Add
	}
	if len(src) == 0 || isBinary(src) {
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
		if d.Kind == "macro" && d.Line == d.End && d.Doc == d.Line && !bytes.Contains(src[d.startByte:d.endByte], []byte("/*")) {
			p.text = append(p.text, [3]string{}) // register tables have millions of these; `show` and `s` find them
			continue
		}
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
type Stats struct {
	Files, Updated, Removed, Failed, TooLarge int
	Out                                       int // number of names in Ignored, before it was cut
	MaxSize                                   int64
	Ignored                                   string // folders and files that LocalConfig leaves out
}

// Skipped tells how many files are too large, or "".
func (s Stats) Skipped() string {
	if s.TooLarge == 0 {
		return ""
	}
	return fmt.Sprintf("%d files are larger than max-size (%s) and not in the index; `shrews status -skipped` lists them\n", s.TooLarge, MB(s.MaxSize))
}

type change struct {
	todo map[string]fileInfo
	gone []int64
	same []fileInfo // new time, old content: after `git checkout` and back, for example
	text bool       // the text index must be built again
}

// diff compares the disk with the index.
func (x *Index) diff(ctx context.Context, full bool) (c change, l *lister, err error) {
	if l, err = x.list(ctx); err != nil {
		return c, nil, err
	}
	c.todo = maps.Clone(l.files)
	rows, err := x.db.QueryContext(ctx, "SELECT id, path, size, mtime, hash, zok, err FROM file")
	if err != nil {
		return c, nil, err
	}
	defer rows.Close()
	var live, inShards int
	for rows.Next() {
		var f fileInfo
		var zok int
		var msg string
		if err := rows.Scan(&f.id, &f.path, &f.size, &f.mtime, &f.hash, &zok, &msg); err != nil {
			return c, nil, err
		}
		now, ok := l.files[f.path]
		same := ok && now.size == f.size && now.mtime == f.mtime
		if same && strings.HasPrefix(msg, readError) { // a change of permissions does not change the time
			if h, err := os.Open(x.path(f.path)); err == nil {
				_ = h.Close()
				same = false
			}
		}
		if ok && !same && msg == "" && now.size == f.size {
			if src, err := readSource(x.path(f.path), now.size); err == nil && hash(src) == f.hash {
				same = true // keep the data, above all the SCIP data
				c.same = append(c.same, fileInfo{id: f.id, mtime: now.mtime})
			}
		}
		if same {
			delete(c.todo, f.path)
			inShards += zok
			if zok == 0 && msg == "" {
				live++
			}
		} else {
			c.gone = append(c.gone, f.id)
		}
	}
	live += len(c.todo)
	lost := inShards > 0 && len(x.shards(ctx)) == 0 // someone deleted the shards
	c.text = lost || live > maxOverlay || full && (live > 0 || len(c.gone) > 0)
	return c, l, rows.Err()
}

// Update makes the symbol data current. With full = true it also rebuilds the text index.
func (x *Index) Update(ctx context.Context, full bool) (st Stats, err error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	e, cmd, start := event{}, "update", time.Now()
	if full {
		cmd = "index"
	}
	defer func() {
		e.Files, e.Changed, e.Failed, e.Skipped = st.Files, st.Updated+st.Removed, st.Failed, st.TooLarge
		x.record(cmd, e, start, err)
	}()
	var c change
	var l *lister
	var pr *progress
	for locked := full; ; locked = true {
		if locked {
			var unlock func()
			if unlock, err = x.lock(ctx, true); err != nil {
				return st, err
			}
			defer unlock()
			pr = x.startProgress(!full)
			defer func() { pr.stop(err) }()
			pr.begin(phaseList, 0)
		}
		if c, l, err = x.diff(ctx, full); err != nil {
			return st, err
		}
		if locked || len(c.todo)+len(c.gone)+len(c.same) == 0 && !c.text {
			break
		} // else compare again with the lock: another process can have done the work
	}
	if len(c.todo) > maxOverlay || c.text { // a question with much work also shows it
		pr.mu.Lock()
		pr.quiet = false
		pr.mu.Unlock()
	}
	for _, f := range c.same {
		if _, err := x.db.ExecContext(ctx, "UPDATE file SET mtime=? WHERE id=?", f.mtime, f.id); err != nil {
			return st, err
		}
	}
	e.List = time.Since(start).Milliseconds()
	st = Stats{Files: len(l.files), Updated: len(c.todo), Removed: len(c.gone), TooLarge: len(l.tooLarge), MaxSize: l.max, Out: len(l.ignored), Ignored: ignoredText(l.ignored)}
	x.folders = l.folders
	if full && st.Out > 0 && x.Live == nil {
		x.Log("left out: %d folders and files, see `shrews status`", st.Out)
	}
	var tb *textBuild
	if len(c.todo)+len(c.gone) > 0 {
		if len(c.todo) > maxOverlay && x.Live == nil {
			x.Log("indexing %d files in %s", len(c.todo), x.Root)
		}
		if c.text && len(c.todo) == len(l.files) { // a first build: read each file one time for both indexes
			if tb, err = x.newText(); err != nil {
				return st, err
			}
		}
		if st.Failed, err = x.apply(ctx, pr, tb, c.todo, c.gone); err != nil {
			if tb != nil {
				tb.abort()
			}
			return st, err
		}
		x.g = nil
		e.Save = time.Since(pr.now.Start).Milliseconds() // the last phase of apply
		e.Parse = time.Since(start).Milliseconds() - e.List - e.Save
	}
	if c.text {
		t := time.Now()
		err = x.buildText(ctx, pr, tb)
		e.Text = time.Since(t).Milliseconds()
	}
	return st, err
}

func hash(b []byte) int64 {
	h := fnv.New64a()
	_, _ = h.Write(b)
	return int64(h.Sum64())
}

const readError = "read: "

// apply parses files in parallel and writes them in one transaction, in the order of their paths.
// With tb, it also gives them to the text index.
func (x *Index) apply(ctx context.Context, pr *progress, tb *textBuild, todo map[string]fileInfo, gone []int64) (failed int, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pr.begin(phaseParse, len(todo))
	type job struct {
		fileInfo
		out chan *parsed // with space for one result, so a worker never waits
	}
	in, order := make(chan job), make(chan job, 256)
	go func() {
		defer close(in)
		defer close(order)
		for _, name := range sortedKeys(todo) { // neighbours on the disk are faster to read
			j := job{todo[name], make(chan *parsed, 1)}
			for _, c := range []chan job{order, in} {
				select {
				case c <- j:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	for range runtime.GOMAXPROCS(0) {
		go func() {
			for j := range in {
				j.out <- x.read(j.fileInfo, tb != nil)
				pr.done.Add(1)
			}
		}()
	}
	docs, textDone := make(chan index.Document, 64), make(chan error, 1)
	go func() {
		var err error
		for d := range docs {
			if err == nil {
				err = tb.add(d)
			}
		}
		textDone <- err
	}()
	endText := sync.OnceValue(func() error { close(docs); return <-textDone })
	defer endText() //nolint:errcheck // the good path looks at the error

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
		// The first build changes the same pages many times: more memory writes them to the disk less often.
		if _, err := tx.Exec("PRAGMA cache_size=-262144"); err != nil {
			return 0, err
		}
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
	for j := range order {
		var p *parsed
		select {
		case p = <-j.out:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
		if p.doc != nil {
			docs <- *p.doc
		}
		if errors.Is(p.err, fs.ErrNotExist) {
			continue // deleted after we listed it
		}
		if p.err != nil {
			failed++
			x.Log("%s: %v", p.path, p.err)
		}
		if err := w.add(p); err != nil {
			return 0, fmt.Errorf("%s: %w", p.path, err)
		}
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if err := endText(); err != nil {
		return 0, err
	}
	pr.begin(phaseSave, 0)
	if old == 0 {
		if err := addIndexes(tx); err != nil {
			return 0, err
		}
		if _, err := tx.Exec("PRAGMA cache_size=-65536"); err != nil {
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
		{&w.file, "INSERT INTO file(path,lang,size,mtime,hash,err) VALUES(?,?,?,?,?,?)"},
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
		"UPDATE sym SET stale=1 WHERE path=(SELECT path FROM file WHERE id=?)",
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
	r, err := w.file.Exec(p.path, p.lang, p.size, p.mtime, p.hash, msg)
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
		if p.text[i][0] == "" {
			continue
		}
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
	for n := d.start - d.Doc; n >= 0 && from > 0; from-- {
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

func isBinary(b []byte) bool { return bytes.IndexByte(b[:min(len(b), binaryPart)], 0) >= 0 }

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

// Exact tells if the index has compiler data.
func (x *Index) Exact(ctx context.Context) bool {
	var n int
	return x.db.QueryRowContext(ctx, "SELECT 1 FROM occ LIMIT 1").Scan(&n) == nil
}

// sizes returns the bytes of all files of the index, and of the text index alone.
func (x *Index) sizes() (size, text int64) {
	_ = filepath.WalkDir(filepath.Join(x.Root, dirName), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if i, err := d.Info(); err == nil {
				size += i.Size()
				if filepath.Ext(p) == ".zoekt" {
					text += i.Size()
				}
			}
		}
		return nil
	})
	return size, text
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
	size, text := x.sizes()
	conf, flags, err := x.Scope(ctx)
	if err != nil {
		return "", err
	}
	s := fmt.Sprintf("root %s\nfiles %d, definitions %d, reference groups %d\nSCIP: %d files, %d symbols\nchanged since the text index: %d files (searched live)\nparse failures: %d files (text search only)\nindex size %.1f MB (text index %.1f MB)\n",
		x.Root, files, defs, refs, exact, syms, live, bad, float64(size)/1e6, float64(text)/1e6)
	local, err := x.readLocal()
	if err != nil {
		return "", err
	}
	s += fmt.Sprintf("left out by default: %s\nleft out by %s: %s\n", strings.Join(builtin, " "), LocalConfig, strings.Join(local.Exclude, " "))
	if len(flags.Add) > 0 {
		s += fmt.Sprintf("added by shrews index -add: %s\n", strings.Join(flags.Add, " "))
	}
	for from, sc := range map[string]Scope{ConfigName: conf, "shrews index": flags} {
		if sc.String() != "" {
			s += fmt.Sprintf("partial index (%s): %s\n", from, sc)
		}
	}
	for _, q := range []string{
		"SELECT lang, count(*) FROM file WHERE lang<>'' GROUP BY 1 ORDER BY 2 DESC",
		"SELECT 'kind '||kind, count(*) FROM def WHERE kind<>'file' GROUP BY 1 ORDER BY 2 DESC",
	} {
		rows, err := x.db.QueryContext(ctx, q)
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
		if err := rows.Err(); err != nil {
			return "", err
		}
	}
	return s, nil
}
