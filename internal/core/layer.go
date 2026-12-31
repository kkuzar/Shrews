package core

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"modernc.org/sqlite"
)

// A layer is a small index of the files that differ from a full index: those of a branch, or of a Git worktree.
// Its db shows both as one: the views hide the files of the full index that are in `hid`. So each question works on it.
// The numbers of files and definitions start here, so that they are never the same as in the full index.
const firstFile, firstDef = 1 << 30, 1 << 40

const views = `
CREATE TEMP VIEW file AS SELECT * FROM main.file UNION ALL SELECT * FROM base.file f WHERE NOT EXISTS (SELECT 1 FROM main.hid WHERE path=f.path);
CREATE TEMP VIEW def AS SELECT * FROM main.def UNION ALL SELECT * FROM base.def d WHERE NOT EXISTS (SELECT 1 FROM base.file f JOIN main.hid h ON h.path=f.path WHERE f.id=d.file);
CREATE TEMP VIEW occ AS SELECT * FROM base.occ o WHERE NOT EXISTS (SELECT 1 FROM base.file f JOIN main.hid h ON h.path=f.path WHERE f.id=o.file);
CREATE TEMP VIEW sym AS SELECT id, symbol, name, parent, path, line, stale OR EXISTS (SELECT 1 FROM main.hid h WHERE h.path=s.path) AS stale FROM base.sym s;
`

type joined struct {
	d    *sqlite.Driver
	name string
}

func (j joined) Connect(context.Context) (driver.Conn, error) { return j.d.Open(j.name) }
func (j joined) Driver() driver.Driver                        { return j.d }

// layer opens a layer on x. root has its files, and dir its index.
func (x *Index) layer(root, dir string) (*Index, error) {
	own, err := open(root, dir)
	if err != nil {
		return nil, err
	}
	own.base = x
	for table, first := range map[string]int64{"file": firstFile, "def": firstDef} {
		var has int
		err := own.db.QueryRow("SELECT count(*) FROM sqlite_sequence WHERE name=?", table).Scan(&has)
		if err == nil && has == 0 {
			_, err = own.db.Exec("INSERT INTO sqlite_sequence SELECT ?1, ?2 WHERE NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name=?1)", table, first)
		}
		if err != nil {
			return nil, errors.Join(err, own.db.Close())
		}
	}
	d := &sqlite.Driver{}
	d.RegisterConnectionHook(func(c sqlite.ExecQuerierContext, _ string) error {
		_, err := c.ExecContext(context.Background(), "ATTACH ? AS base", []driver.NamedValue{{Ordinal: 1, Value: filepath.Join(x.dir, "index.db")}})
		if err == nil {
			_, err = c.ExecContext(context.Background(), "PRAGMA base.cache_size=-65536;"+views, nil)
		}
		return err
	})
	l := &Index{Root: root, dir: dir, base: x, own: own, db: sql.OpenDB(joined{d, dsn(filepath.Join(dir, "index.db"), indexPragmas...)})}
	l.follow(x)
	return l, nil
}

// follow takes the way to talk to the user from y.
func (x *Index) follow(y *Index) { x.Version, x.Log, x.Live = y.Version, y.Log, y.Live }

// full is the full index: x, or the one below it.
func (x *Index) full() *Index {
	if x.base != nil {
		return x.base
	}
	return x
}

// parts are the indexes that x joins, with the files that differ first.
func (x *Index) parts() []*Index {
	if x.own != nil {
		return []*Index{x.own, x.base}
	}
	return []*Index{x}
}

// hidden gives the files that the full index does not answer for.
func (x *Index) hidden(ctx context.Context) (map[string]bool, error) {
	out := map[string]bool{}
	return out, each(ctx, x.own.db, func(rows *sql.Rows) error {
		var p string
		err := rows.Scan(&p)
		out[p] = true
		return err
	}, "SELECT path FROM hid")
}

func (x *Index) hide(ctx context.Context, want map[string]bool) error {
	has, err := x.hidden(ctx)
	if err != nil || maps.Equal(has, want) {
		return err
	}
	tx, err := x.own.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no effect after a commit
	if _, err := tx.Exec("DELETE FROM hid; INSERT INTO meta VALUES('gen',1) ON CONFLICT(k) DO UPDATE SET v=v+1"); err != nil {
		return err
	}
	put, err := tx.Prepare("INSERT INTO hid VALUES(?)")
	if err != nil {
		return err
	}
	for p := range want {
		if _, err := put.Exec(p); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// linked gives the main folder of a Git worktree and the name of the worktree, or "".
func linked(root string) (main, name string) {
	b, err := os.ReadFile(filepath.Join(root, ".git")) // in the main folder this is a folder
	if err != nil || !strings.Contains(filepath.ToSlash(string(b)), "/worktrees/") {
		return "", ""
	}
	out, _ := (&Index{Root: root}).git(context.Background(), "rev-parse", "--path-format=absolute", "--git-common-dir", "--absolute-git-dir")
	common, dir, ok := strings.Cut(out, "\n")
	if !ok || filepath.Base(common) != ".git" { // a bare repository has no main folder
		return "", ""
	}
	return filepath.Dir(common), filepath.Base(dir)
}

const treePrefix = "worktree%20" // the name of a branch has no space

// openTree opens a worktree as a layer on the index of the main folder. nil: the worktree needs an index of its own.
func openTree(root string) (*Index, error) {
	main, name := linked(root)
	if main == "" || fileExists(filepath.Join(root, dirName, "index.db")) || !fileExists(filepath.Join(main, dirName, "index.db")) {
		return nil, nil
	}
	b, err := Open(main)
	if err != nil {
		return nil, err
	}
	if !b.allBranches(context.Background()) {
		return nil, b.Close()
	}
	if err := b.safe(context.Background(), treePrefix+name); err != nil {
		return nil, errors.Join(err, b.Close())
	}
	x, err := b.layer(root, filepath.Join(b.dir, branchDir, treePrefix+name))
	if err != nil {
		return nil, errors.Join(err, b.Close())
	}
	x.tree, x.refresh = true, x.compareTree
	return x, nil
}

// Main is the main folder when x is a worktree that uses its index, or "".
func (x *Index) Main() string {
	if x.tree {
		return x.base.Root
	}
	return ""
}

// compareTree finds the files of the worktree that differ from the main folder, with those that are not committed.
// Git knows that a file is the same in both when it is the same as in one commit.
func (x *Index) compareTree(ctx context.Context) (st Stats, err error) {
	x.base.follow(x)
	x.own.follow(x)
	head, err := x.base.git(ctx, "rev-parse", "-q", "--verify", "HEAD")
	if err != nil { // the main folder is on a branch without a commit
		if head, err = x.own.git(ctx, "rev-parse", "-q", "--verify", "HEAD"); err != nil {
			return st, fmt.Errorf("no commit in %s and in %s", x.base.Root, x.Root)
		}
	}
	var here, there map[string]diffFile
	var tracked string
	var l *lister
	gen, err := x.base.settle(ctx, func() error {
		errs := make(chan error, 4)
		go func() { var err error; here, err = x.own.differ(ctx, head); errs <- err }()
		go func() { var err error; there, err = x.base.differ(ctx, head); errs <- err }()
		go func() { var err error; tracked, err = x.own.git(ctx, "ls-files", "-z"); errs <- err }()
		go func() { var err error; l, err = x.disk().list(ctx); errs <- err }()
		for range 4 {
			err = firstErr(err, <-errs)
		}
		return err
	})
	if err != nil {
		return st, err
	}
	rows, err := x.base.files(ctx, "")
	if err != nil {
		return st, err
	}
	same, hidden := map[string]bool{}, map[string]bool{}
	for p := range strings.SplitSeq(tracked, "\x00") {
		_, a := here[p]
		_, b := there[p]
		if _, ok := l.files[p]; ok && !a && !b {
			same[p] = true
		}
	}
	for _, m := range []map[string]diffFile{here, there} {
		for p := range m {
			hidden[p] = true
		}
	}
	x.folders = l.folders
	n := len(l.files)
	for _, f := range rows {
		if same[f.path] {
			delete(l.files, f.path)
		} else {
			hidden[f.path] = true
		}
	}
	for p := range l.files {
		hidden[p] = true
	}
	x.own.only = sortedKeys(l.files)
	mine, err := x.own.Update(ctx, false)
	return Stats{Files: n, Updated: mine.Updated, Removed: mine.Removed, Failed: mine.Failed, TooLarge: len(l.tooLarge), MaxSize: l.max,
		Out: len(l.ignored), Ignored: ignoredText(l.ignored)}, firstErr(err, x.hide(ctx, hidden), x.fits(ctx, gen))
}

// settle compares the disk with something else, and then makes the index current. When the index changed, the files
// changed too, perhaps after the comparison, so it starts again. At the end, both saw the same files.
func (x *Index) settle(ctx context.Context, compare func() error) (gen string, err error) {
	for range 5 {
		gen = x.gen(ctx)
		if err := compare(); err != nil {
			return "", err
		}
		if _, err := x.Update(ctx, false); err != nil {
			return "", err
		}
		if gen == x.gen(ctx) {
			break
		}
	}
	return gen, nil
}

// disk sees all files in the folder of a worktree, not only those that differ.
func (x *Index) disk() *Index {
	return &Index{Root: x.Root, dir: x.dir, base: x.base, db: x.own.db, Log: x.Log}
}

// gen changes with each update of the index.
func (x *Index) gen(ctx context.Context) (v string) {
	_ = x.db.QueryRowContext(ctx, "SELECT v FROM main.meta WHERE k='gen'").Scan(&v)
	return v
}

// fits remembers for which state of the full index the layer is right.
func (x *Index) fits(ctx context.Context, base string) error {
	x.seen.Store(base + " " + x.own.gen(ctx))
	return nil
}

// steady repeats a question on a layer when another process changed one of the two indexes at the same time.
func (x *Index) steady(ctx context.Context, w *meter, f func(w *meter) error) error {
	for try := 1; ; try++ {
		var b bytes.Buffer
		m := &meter{Writer: &b}
		seen := x.seen.Load()
		x.torn.Store(false)
		err := f(m)
		if try == 5 || ctx.Err() != nil || !x.torn.Load() && seen == x.base.gen(ctx)+" "+x.own.gen(ctx) {
			w.miss, w.cut, w.exact = m.miss, m.cut, m.exact
			_, e := w.Write(b.Bytes())
			return firstErr(err, e)
		}
		if _, err := x.Update(ctx, false); err != nil {
			return err
		}
	}
}

func (x *Index) allBranches(ctx context.Context) bool {
	var n int
	return x.db.QueryRowContext(ctx, "SELECT 1 FROM meta WHERE k='branches'").Scan(&n) == nil
}

// SetBranches makes Branches index all local branches that are not merged, and lets the worktrees use this index.
func (x *Index) SetBranches(ctx context.Context, on bool) error {
	if main, _ := linked(x.Root); main != "" {
		return fmt.Errorf("this is a worktree; the option -branches is for its main folder: shrews -C %s index -branches", main)
	}
	if !on {
		_, err := x.db.ExecContext(ctx, "DELETE FROM meta WHERE k='branches'")
		return err
	}
	if err := x.safe(ctx, ""); err != nil {
		return err
	}
	out, _ := x.git(ctx, "worktree", "list", "--porcelain")
	for l := range strings.Lines(out) {
		if p, ok := strings.CutPrefix(strings.TrimSpace(l), "worktree "); ok && fileExists(filepath.Join(p, ".git")) && fileExists(filepath.Join(p, dirName, "index.db")) {
			if main, _ := linked(p); main != "" {
				x.Log("the worktree %s has a full index of its own. To use this one: shrews -C %s clean", p, p)
			}
		}
	}
	_, err := x.db.ExecContext(ctx, "INSERT OR REPLACE INTO meta VALUES('branches',1)")
	return err
}

func (x *Index) notHere(cmd string) error {
	return fmt.Errorf("this worktree uses the index of its main folder; change it there: shrews -C %s %s", x.base.Root, cmd)
}

func sameFile(a, b string) bool {
	s, err := os.Stat(a)
	t, err2 := os.Stat(b)
	return firstErr(err, err2) == nil && os.SameFile(s, t)
}

func first(a, _ string) string { return a }
