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
	"iter"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sourcegraph/zoekt/index"
	"modernc.org/sqlite" // pure Go SQLite driver
	sqlite3 "modernc.org/sqlite/lib"
)

const (
	dirName       = ".shrews"
	schemaVersion = 2
	maxFileSize   = 2 << 20
	// Above this number of changed files, a query rebuilds the text index too.
	maxOverlay = 500
	// Source that waits for the writer: 4096 files, but not more than 64 MB. A slow file must not stop the others.
	maxWaiting, waitUnit = 4096, 16 << 10
)

// def.id and file.id are never used twice, so an old id cannot show a different definition or file.
// file.def is the id of its first definition; the others follow. file.uses is the number of its uses in the segments, see uses.go.
// mapfile, link, top and hop are the stored map, see graph.go. hid is for a layer, see layer.go.
// sym.stale = 1: the file that defines the symbol changed after the SCIP run.
// zok = 1: the Zoekt shards hold this version of the file. scip = 1: the SCIP data is for this version.
const schema = `
CREATE TABLE IF NOT EXISTS meta(k TEXT PRIMARY KEY, v TEXT);
CREATE TABLE file(id INTEGER PRIMARY KEY AUTOINCREMENT, path TEXT UNIQUE, lang TEXT, size INT, mtime INT, hash INT, def INT, uses INT, zok INT DEFAULT 0, scip INT DEFAULT 0, err TEXT DEFAULT '');
CREATE TABLE def(id INTEGER PRIMARY KEY AUTOINCREMENT, file INT, name TEXT, parent TEXT, kind TEXT, doc INT, line INT, end INT, sig TEXT);
CREATE TABLE seg(id INTEGER PRIMARY KEY AUTOINCREMENT, n INT);
CREATE TABLE post(seg INT, first TEXT, data BLOB);
CREATE TABLE sym(id INTEGER PRIMARY KEY, symbol TEXT UNIQUE, name TEXT, parent TEXT, path TEXT DEFAULT '', line INT DEFAULT 0, stale INT DEFAULT 0);
CREATE TABLE occ(sym INT, file INT, def INT, line INT);
CREATE TABLE mapfile(id INTEGER PRIMARY KEY, path TEXT, lang TEXT);
CREATE TABLE link(s INT, t INT, n INT, exact INT);
CREATE TABLE top(def INTEGER PRIMARY KEY, used INT, uses INT);
CREATE TABLE hop(s INT, t INT, n INT, exact INT);
CREATE TABLE hid(path TEXT PRIMARY KEY) WITHOUT ROWID;
`

// indexes are apart from the tables, because the first build is faster when it adds them at the end.
var indexes = map[string]string{
	"def_name": "def(name)",
	"def_file": "def(file)",
	"post_seg": "post(seg, first)",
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
	folders map[string]int                       // see lister
	dir     string                               // of the index
	live    []fileInfo                           // non-nil only for one narrow text query
	only    []string                             // these files are the full index, see layer
	base    *Index                               // the full index below this one, see layer
	own     *Index                               // the files that differ from base. db joins both
	tree    bool                                 // a layer for a Git worktree
	seen    atomic.Value                         // see fits
	torn    atomic.Bool                          // a file of the full index changed after its update
	refresh func(context.Context) (Stats, error) // makes a layer current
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
// A Git worktree can use the index of its main folder, see openTree.
func Open(root string) (*Index, error) {
	if x, err := openTree(root); x != nil || err != nil {
		return x, err
	}
	dir := filepath.Join(root, dirName)
	first := !fileExists(filepath.Join(dir, "index.db"))
	if first && fileExists(filepath.Join(root, ".git")) { // a repository can hold a link with this name, and Shrews must not write through it
		out, _ := (&Index{Root: root}).git(context.Background(), "ls-files", "-s", "--", ":(icase)"+dirName)
		if strings.HasPrefix(out, "120000") || strings.Contains(out, "\n120000") {
			return nil, fmt.Errorf("the repository holds a link in %s; remove it from Git first", dirName)
		}
	}
	x, err := open(root, dir)
	if err != nil {
		return nil, err
	}
	// The folder ignores itself, so the user does not have to change .gitignore.
	for name, text := range map[string]string{filepath.Join(dir, ".gitignore"): "*\n", filepath.Join(root, LocalConfig): defaultConfig} {
		if !fileExists(name) {
			err = firstErr(err, os.WriteFile(name, []byte(text), 0o644))
		}
	}
	if main, _ := linked(root); first && main != "" {
		_, e := x.db.Exec("INSERT OR REPLACE INTO meta VALUES('notice',?)", fmt.Sprintf("this worktree gets a full index of its own. To share the one of the main folder: shrews clean, then shrews -C %s index -branches", main))
		err = firstErr(err, e)
	}
	if err != nil {
		return nil, errors.Join(err, x.db.Close())
	}
	return x, nil
}

var indexPragmas = []string{"busy_timeout(60000)", "page_size(32768)", "synchronous(OFF)", "cache_size(-65536)"}

func open(root, dir string) (*Index, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	x := &Index{Root: root, Log: func(string, ...any) {}, dir: dir}
	var err error
	if x.db, err = openDB(filepath.Join(dir, "index.db"), indexPragmas...); err != nil {
		return nil, err
	}
	if err := x.migrate(); err != nil {
		return nil, errors.Join(err, x.db.Close())
	}
	return x, nil
}

func isBusy(err error) bool {
	var e *sqlite.Error
	return errors.As(err, &e) && e.Code()&0xff == sqlite3.SQLITE_BUSY
}

func openDB(file string, pragmas ...string) (*sql.DB, error) {
	return sql.Open("sqlite", dsn(file, pragmas...))
}

func dsn(file string, pragmas ...string) string {
	p := filepath.ToSlash(file)
	if p[0] != '/' { // C:/...
		p = "/" + p
	}
	u := url.URL{Scheme: "file", Path: p, RawQuery: url.Values{"_txlock": {"immediate"}, "_pragma": pragmas}.Encode()}
	return u.String() // the URL escapes characters such as # and ?
}

func (x *Index) migrate() error {
	var v int
	if err := x.db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	if v == schemaVersion { // the usual case needs no write lock
		return nil
	}
	unlock, err := x.lock(context.Background(), true)
	if err != nil {
		return err
	}
	defer unlock()
	// The file keeps this mode. Two processes that set it at the same time would stop each other.
	if _, err := x.db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		return err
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
	if v > schemaVersion {
		return fmt.Errorf("the index has format %d, this program needs format %d: delete the folder %s and run `shrews index`", v, schemaVersion, x.dir)
	}
	if v > 0 { // the scope in meta stays
		notice := "this version of Shrews needs a new index and makes it now"
		if x.Exact(context.Background()) {
			notice += "; for [exact] answers, run `shrews scip` again after it"
		}
		if _, err := tx.Exec("DROP TABLE file; DROP TABLE name; DROP TABLE def; DROP TABLE ref; DROP TABLE ft; DROP TABLE sym; DROP TABLE occ; DELETE FROM meta WHERE k='zoekt'; INSERT INTO meta VALUES('notice',?)", notice); err != nil {
			return err
		}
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
	db, err := openDB(filepath.Join(x.dir, "lock.db"), timeout)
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
		if !wait || ctx.Err() != nil || !isBusy(err) {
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
	unlock, err := (&Index{Root: root, dir: dir}).lock(context.Background(), false)
	if isBusy(err) {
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
	err := x.db.Close()
	if x.own != nil {
		err = errors.Join(err, x.own.Close())
	}
	if x.tree {
		err = errors.Join(err, x.base.Close())
	}
	return err
}

// path gives the place of a file on the disk. The files of a layer that do not differ are in the main folder.
func (x *Index) path(rel string) string {
	if x.own != nil {
		var n int
		if x.own.db.QueryRow("SELECT 1 FROM hid WHERE path=?", rel).Scan(&n) != nil {
			x = x.base
		}
	}
	return filepath.Join(x.Root, filepath.FromSlash(rel))
}

type fileInfo struct {
	id          int64
	path        string
	size, mtime int64
	hash        int64 // of the content
	zok         bool  // the text shards hold this version
}

type parsed struct {
	fileInfo
	lang string
	defs []Def
	uses []use       // without the number of the file
	text [][3]string // name, path and body words of each definition
	err  error
	doc  *index.Document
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
		var refs []Ref
		p.defs, refs, p.err = parse(p.lang, src)
		for _, r := range refs {
			p.uses = append(p.uses, use{name: r.Name, def: r.Def + 1, call: r.Call, at: packLines(r.Lines)})
		}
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
	todo  map[string]fileInfo
	gone  []int64
	same  []fileInfo // new time, old content: after `git checkout` and back, for example
	text  bool       // the text index must be built again
	words bool       // the words of `find` are lost
}

// diff compares the disk with the index.
func (x *Index) diff(ctx context.Context, full bool) (c change, l *lister, err error) {
	if l, err = x.list(ctx); err != nil {
		return c, nil, err
	}
	c.todo = maps.Clone(l.files)
	// Indexes built before Rust module declarations were recognized need one reparse.
	var modules bool
	if err := x.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM meta WHERE k='rustModules')").Scan(&modules); err != nil {
		return c, nil, err
	}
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
		if !modules && strings.HasSuffix(f.path, ".rs") {
			c.gone = append(c.gone, f.id)
			continue
		}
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
	if db, _, _ := x.words(ctx); db != nil {
		_ = db.Close()
	} else {
		c.words = len(l.files) > len(c.todo)
	}
	return c, l, rows.Err()
}

// Update makes the symbol data current. With full = true it also rebuilds the text index.
func (x *Index) Update(ctx context.Context, full bool) (st Stats, err error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.own != nil {
		return x.refresh(ctx)
	}
	e, cmd, start := event{}, "update", time.Now()
	if full {
		cmd = "index"
	}
	defer func() {
		e.Files, e.Changed, e.Failed, e.Skipped = st.Files, st.Updated+st.Removed, st.Failed, st.TooLarge
		x.record(cmd, e, start, err)
	}()
	var notice string // from migrate, perhaps in a process that made no update
	if x.db.QueryRowContext(ctx, "SELECT v FROM meta WHERE k='notice'").Scan(&notice) == nil {
		x.Log("%s", notice)
		if _, err := x.db.ExecContext(ctx, "DELETE FROM meta WHERE k='notice'"); err != nil {
			return st, err
		}
	}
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
		if locked || len(c.todo)+len(c.gone)+len(c.same) == 0 && !c.text && !c.words {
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
	if c.words {
		c.todo = l.files // apply keeps the rows of the files that did not change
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
		if st.Failed, err = x.applyBatches(ctx, pr, tb, c, 8192); err != nil {
			if tb != nil {
				tb.abort()
			}
			return st, err
		}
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

// Commit completed batches under the existing writer lock. After interruption
// diff checks them against disk again. Text shards still publish as one set.
func (x *Index) applyBatches(ctx context.Context, pr *progress, tb *textBuild, c change, size int) (int, error) {
	if len(c.todo) <= size || len(c.gone) != 0 || c.words || x.only != nil {
		return x.apply(ctx, pr, tb, c)
	}
	failed, done := 0, 0
	for names := range slices.Chunk(sortedKeys(c.todo), size) {
		batch := change{todo: make(map[string]fileInfo, len(names))}
		for _, name := range names {
			batch.todo[name] = c.todo[name]
		}
		n, err := x.apply(ctx, pr, tb, batch)
		failed += n
		if err != nil {
			return failed, err
		}
		done += len(names)
		x.Log("checkpoint: saved %d of %d files", done, len(c.todo))
	}
	return failed, nil
}

// apply parses files in parallel and writes them in one transaction, in the order of their paths.
// With tb, it also gives them to the text index.
func (x *Index) apply(ctx context.Context, pr *progress, tb *textBuild, c change) (failed int, err error) {
	defer debug.SetGCPercent(debug.SetGCPercent(50)) // 20% less memory on Unreal Engine, at the same speed
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pr.begin(phaseParse, len(c.todo))
	type job struct {
		fileInfo
		out chan *parsed // with space for one result, so a worker never waits
	}
	in, order, waiting := make(chan job), make(chan job, maxWaiting), make(chan struct{}, maxWaiting)
	room := func(f fileInfo) int { return int(min(f.size/waitUnit+1, maxWaiting)) }
	go func() {
		defer close(in)
		defer close(order)
		for _, name := range sortedKeys(c.todo) { // neighbours on the disk are faster to read
			j := job{c.todo[name], make(chan *parsed, 1)}
			for range room(j.fileInfo) {
				select {
				case waiting <- struct{}{}:
				case <-ctx.Done():
					return
				}
			}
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
	addText, endText := sink(64, func(d *index.Document) error { return tb.add(*d) })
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
	defer w.uses.end() //nolint:errcheck // see endText
	if w.words, err = x.changeWords(ctx, old == 0 || c.words); err != nil {
		return 0, err
	}
	defer w.words.close()
	w.keep = c.words
	for _, id := range c.gone {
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
			addText(p.doc)
		}
		for range room(j.fileInfo) {
			<-waiting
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
	if err := w.uses.join(); err != nil {
		return 0, err
	}
	w.uses.flush()
	if err := w.uses.end(); err != nil {
		return 0, err
	}
	if old == 0 {
		if err := addIndexes(tx); err != nil {
			return 0, err
		}
	}
	if err := w.words.commit(); err != nil {
		return 0, err
	}
	if _, err := tx.Exec("INSERT OR IGNORE INTO meta VALUES('rustModules',1); INSERT INTO meta VALUES('gen',1) ON CONFLICT(k) DO UPDATE SET v=v+1; INSERT OR REPLACE INTO meta VALUES('words',?)",
		fmt.Sprint(w.words.file, " ", w.words.n)); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	if w.words.n == 1 {
		x.dropWords(w.words.file)
	}
	return failed, nil
}

type writer struct {
	tx                        *sql.Tx
	file, def, idByPath, same *sql.Stmt
	uses                      *packer
	words                     *wordWriter
	keep                      bool  // only the words of a file are new when its content is the same
	next                      int64 // id of the next definition
}

func newWriter(tx *sql.Tx) (w *writer, err error) {
	w = &writer{tx: tx}
	for _, s := range []struct {
		p **sql.Stmt
		q string
	}{
		{&w.file, "INSERT INTO file(path,lang,size,mtime,hash,def,uses,err) VALUES(?,?,?,?,?,?,?,?)"},
		{&w.def, "INSERT INTO def VALUES(?,?,?,?,?,?,?,?,?)"},
		{&w.idByPath, "SELECT id FROM file WHERE path=?"},
		{&w.same, "SELECT def FROM file WHERE path=? AND hash=? AND err=?"},
	} {
		if *s.p, err = tx.Prepare(s.q); err != nil {
			return nil, err
		}
	}
	if err := tx.QueryRow("SELECT coalesce(max(seq),0)+1 FROM sqlite_sequence WHERE name='def'").Scan(&w.next); err != nil {
		return nil, err
	}
	w.uses, err = newPacker(tx)
	return w, err
}

// remove deletes the rows of a file. Its uses stay in their segment, see packer.join.
func (w *writer) remove(id int64) error {
	if _, err := w.tx.Exec("UPDATE sym SET stale=1 WHERE path=(SELECT path FROM file WHERE id=?)", id); err != nil {
		return err
	}
	defs, err := ids(w.tx, "SELECT id FROM def WHERE file=?", id)
	if err != nil {
		return err
	}
	for _, d := range defs {
		if _, err := w.words.del.Exec(d); err != nil {
			return err
		}
	}
	_, err = w.tx.Exec("DELETE FROM def WHERE file=?1; DELETE FROM occ WHERE file=?1; DELETE FROM file WHERE id=?1", id)
	return err
}

func (w *writer) add(p *parsed) error {
	msg := ""
	if p.err != nil {
		msg = p.err.Error()
	}
	var old int64
	if w.keep && w.same.QueryRow(p.path, p.hash, msg).Scan(&old) == nil {
		w.words.put(wordRows{old, p.text})
		return nil
	}
	// A second process can have indexed the same change while we waited for the lock.
	if w.idByPath.QueryRow(p.path).Scan(&old) == nil {
		if err := w.remove(old); err != nil {
			return err
		}
	}
	r, err := w.file.Exec(p.path, p.lang, p.size, p.mtime, p.hash, w.next, len(p.uses), msg)
	if err != nil {
		return err
	}
	file, _ := r.LastInsertId()
	w.words.put(wordRows{w.next, p.text})
	for _, d := range p.defs {
		if _, err := w.def.Exec(w.next, file, d.Name, d.Parent, d.Kind, d.Doc, d.Line, d.End, d.Sig); err != nil {
			return err
		}
		w.next++
	}
	for i := range p.uses {
		p.uses[i].file = file
	}
	w.uses.add(p.uses)
	return nil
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

// wordsOf gives the parts of s: capitals with the small letters and digits after them, small letters and digits, or other letters.
func wordsOf(s string) iter.Seq[string] {
	return func(yield func(string) bool) {
		from, last := 0, byte(0)
		for i, r := range s {
			c := byte(0)
			switch {
			case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
				c = 'l'
			case r >= 'A' && r <= 'Z':
				c = 'U'
			case r < utf8.RuneSelf:
			case unicode.IsLower(r):
				c = 'l'
			case unicode.IsUpper(r):
				c = 'U'
			case unicode.Is(unicode.Lo, r):
				c = 'o'
			}
			if c != last && (last != 'U' || c != 'l') {
				if last != 0 && !yield(s[from:i]) {
					return
				}
				from = i
			}
			last = c
		}
		if last != 0 {
			yield(s[from:])
		}
	}
}

// split breaks identifiers into words: parseHTTPRequest -> parse http request.
func split(s string) string {
	var b strings.Builder
	for w := range wordsOf(s) {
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
	_ = filepath.WalkDir(x.dir, func(p string, d fs.DirEntry, err error) error {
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
	err := x.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM file),(SELECT count(*) FROM def WHERE kind<>'file'),(SELECT coalesce(sum(uses),0) FROM file),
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
	if x.own != nil {
		var own int
		if err := x.own.db.QueryRowContext(ctx, "SELECT count(*) FROM file").Scan(&own); err != nil {
			return "", err
		}
		s += fmt.Sprintf("a part of the index in %s, with %d files of its own\n", x.base.Root, own)
	}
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
