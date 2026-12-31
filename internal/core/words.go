package core

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The words of `find` have their own database, so that two threads can write. Each first index makes a new file.
// The entry `words` in the main database has the name of the current file and the number of its last change.
// After a crash between the two commits the numbers differ, and the next update makes the file again.
type wordWriter struct {
	db   *sql.DB
	tx   *sql.Tx
	file string
	n    int // of this change
	del  *sql.Stmt
	put  func(wordRows)
	end  func() error
}

// wordRows are the name, path and body words of definitions with the numbers id, id+1, ...
type wordRows struct {
	id   int64
	text [][3]string
}

// words opens the current words. nil = they are lost, or they do not fit the main database.
func (x *Index) words(ctx context.Context) (db *sql.DB, file string, n int) {
	var v string
	_ = x.db.QueryRowContext(ctx, "SELECT v FROM meta WHERE k='words'").Scan(&v)
	if _, err := fmt.Sscan(v, &file, &n); err != nil || !fileExists(filepath.Join(x.Root, dirName, file)) {
		return nil, "", 0
	}
	db, err := openDB(filepath.Join(x.Root, dirName, file), "busy_timeout(60000)", "synchronous(OFF)", "cache_size(-65536)")
	if err != nil {
		return nil, "", 0
	}
	var has int
	if db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&has) != nil || has != n {
		_ = db.Close()
		return nil, "", 0
	}
	return db, file, n
}

// changeWords starts a change of the current words, or a new file.
func (x *Index) changeWords(ctx context.Context, fresh bool) (_ *wordWriter, err error) {
	w := &wordWriter{}
	if !fresh {
		w.db, w.file, w.n = x.words(ctx)
	}
	if fresh = w.db == nil; fresh {
		var used string
		_ = x.db.QueryRowContext(ctx, "SELECT v FROM meta WHERE k='words'").Scan(&used)
		used, _, _ = strings.Cut(used, " ")
		x.dropWords(cmp.Or(used, "none")) // from updates that did not end
		w.file, w.n = fmt.Sprintf("words-%d.db", time.Now().UnixNano()), 0
		if w.db, err = openDB(filepath.Join(x.Root, dirName, w.file), "page_size(32768)", "journal_mode(OFF)", "synchronous(OFF)", "cache_size(-65536)"); err != nil {
			return nil, err
		}
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, w.db.Close())
		}
	}()
	if w.tx, err = w.db.BeginTx(ctx, nil); err != nil {
		return nil, err
	}
	if fresh {
		if _, err = w.tx.Exec(`CREATE VIRTUAL TABLE ft USING fts5(name, path, body, content='', contentless_delete=1, tokenize='porter');
			INSERT INTO ft(ft, rank) VALUES('hashsize', 67108864), ('automerge', 0)`); err != nil {
			return nil, err
		}
	}
	if w.del, err = w.tx.Prepare("DELETE FROM ft WHERE rowid=?"); err != nil {
		return nil, err
	}
	add, err := w.tx.Prepare("INSERT INTO ft(rowid,name,path,body) VALUES(?,?,?,?)")
	if err != nil {
		return nil, err
	}
	w.n++
	w.put, w.end = sink(64, func(r wordRows) error {
		for i, t := range r.text {
			if t[0] == "" {
				continue
			}
			if _, err := add.Exec(r.id+int64(i), t[0], t[1], t[2]); err != nil {
				return err
			}
		}
		return nil
	})
	return w, nil
}

// commit saves the change. The next commit of the main database must make it the current one.
func (w *wordWriter) commit() error {
	if err := w.end(); err != nil {
		return err
	}
	if w.n == 1 { // small changes come next
		if _, err := w.tx.Exec("INSERT INTO ft(ft, rank) VALUES('hashsize', 1048576), ('automerge', 4)"); err != nil {
			return err
		}
	}
	if _, err := w.tx.Exec(fmt.Sprintf("PRAGMA user_version=%d", w.n)); err != nil {
		return err
	}
	if err := w.tx.Commit(); err != nil {
		return err
	}
	_, err := w.db.Exec("PRAGMA journal_mode=WAL") // questions can read during a change
	return err
}

func (w *wordWriter) close() {
	_ = w.end()
	_ = w.tx.Rollback() // no effect after a commit
	_ = w.db.Close()
}

// dropWords deletes all files with words but one.
func (x *Index) dropWords(keep string) {
	for _, f := range listDir(filepath.Join(x.Root, dirName), "words*") {
		if !strings.HasPrefix(filepath.Base(f), keep) {
			_ = os.Remove(f) // Windows can hold it open; the next first index deletes it
		}
	}
}
