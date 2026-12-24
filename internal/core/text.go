package core

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sourcegraph/zoekt"
	"github.com/sourcegraph/zoekt/index"
	"github.com/sourcegraph/zoekt/query"
)

// memFile lets Zoekt read a shard from memory.
type memFile []byte

func (m memFile) Read(off, sz uint32) ([]byte, error) {
	if uint64(off)+uint64(sz) > uint64(len(m)) {
		return nil, fmt.Errorf("read past the end of the memory shard")
	}
	return m[off : off+sz], nil
}
func (m memFile) Size() (uint32, error) { return uint32(len(m)), nil }
func (m memFile) Close()                {}
func (m memFile) Name() string          { return "live" }

func (x *Index) files(ctx context.Context, where string) ([]fileInfo, error) {
	rows, err := x.db.QueryContext(ctx, "SELECT id, path, size, mtime FROM file "+where)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []fileInfo
	for rows.Next() {
		var f fileInfo
		if err := rows.Scan(&f.id, &f.path, &f.size, &f.mtime); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// buildText writes all Zoekt shards to a new folder, then switches to it.
func (x *Index) buildText(ctx context.Context) error {
	t := time.Now()
	files, err := x.files(ctx, "ORDER BY path")
	if err != nil {
		return err
	}
	name := fmt.Sprintf("zoekt-%d", time.Now().UnixNano())
	dir := filepath.Join(x.Root, dirName, name)
	// LargeFiles: without it Zoekt silently leaves out files with many different trigrams.
	opts := index.Options{IndexDir: dir, DisableCTags: true, SizeMax: maxFileSize, ShardMax: 24 << 20, Parallelism: runtime.GOMAXPROCS(0) / 2, LargeFiles: []string{"**"}, RepositoryDescription: zoekt.Repository{Name: filepath.Base(x.Root)}}
	opts.SetDefaults()
	b, err := index.NewBuilder(opts)
	if err != nil {
		return err
	}
	for part := range slices.Chunk(files, 256) {
		docs := make([]index.Document, len(part))
		errs := make([]error, len(part))
		var wg sync.WaitGroup
		for i, f := range part {
			wg.Go(func() {
				docs[i].Name = f.path
				if docs[i].Content, errs[i] = os.ReadFile(x.path(f.path)); errs[i] == nil {
					index.DetermineLanguageIfUnknown(&docs[i]) // the slow step of Add
				}
			})
		}
		wg.Wait()
		for i, d := range docs {
			err := errs[i]
			if err == nil {
				err = b.Add(d)
			} else if os.IsNotExist(err) {
				err = nil
			}
			if err = firstErr(err, ctx.Err()); err != nil {
				b.Abort()
				return firstErr(err, os.RemoveAll(dir))
			}
		}
	}
	if err := b.Finish(); err != nil {
		return err
	}
	tx, err := x.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no effect after a commit
	if _, err := tx.Exec("UPDATE file SET zok=0"); err != nil {
		return err
	}
	for _, f := range files {
		// A file that changed during the build stays live.
		if st, err := os.Lstat(x.path(f.path)); err == nil && st.Size() == f.size && st.ModTime().UnixNano() == f.mtime {
			if _, err := tx.Exec("UPDATE file SET zok=1 WHERE id=?", f.id); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec("INSERT INTO meta VALUES('zoekt',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v", name); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	old, _ := filepath.Glob(filepath.Join(x.Root, dirName, "zoekt-*"))
	for _, o := range old {
		if o != dir {
			_ = os.RemoveAll(o) // Windows can hold a shard open; the next build removes it
		}
	}
	x.Log("text index: %d files in %s", len(files), since(t))
	return nil
}

func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

// Hit is one line that matches a text search.
type Hit struct {
	Path string
	Line int
	Text string
}

// Text runs a Zoekt query on the shards and, for changed files, on a small index in memory.
func (x *Index) Text(ctx context.Context, q string) (hits []Hit, err error) {
	pq, err := query.Parse(q)
	if err != nil {
		return nil, fmt.Errorf("bad search query: %w", err)
	}
	live, err := x.files(ctx, "WHERE zok=0")
	if err != nil {
		return nil, err
	}
	okFiles, err := x.files(ctx, "WHERE zok=1")
	if err != nil {
		return nil, err
	}
	fresh := make(map[string]bool, len(okFiles))
	for _, f := range okFiles {
		fresh[f.path] = true
	}
	type match struct {
		score float64
		path  string
		hits  []Hit
	}
	var res []match
	run := func(s zoekt.Searcher, keep func(string) bool) error {
		defer s.Close()
		r, err := s.Search(ctx, pq, &zoekt.SearchOptions{ShardMaxMatchCount: 100_000, TotalMaxMatchCount: 100_000, MaxWallTime: 20 * time.Second})
		if err != nil {
			return err
		}
		for _, f := range r.Files {
			if !keep(f.FileName) {
				continue
			}
			m := match{score: f.Score, path: f.FileName}
			for _, l := range f.LineMatches { // the text is in the mapped shard: copy it before Close
				h := Hit{Path: f.FileName, Line: l.LineNumber, Text: strings.TrimSpace(string(l.Line))}
				if l.FileName {
					h.Line, h.Text = 0, ""
				}
				m.hits = append(m.hits, h)
			}
			res = append(res, m)
		}
		return nil
	}
	var name string
	if x.db.QueryRowContext(ctx, "SELECT v FROM meta WHERE k='zoekt'").Scan(&name) == nil {
		shards, _ := filepath.Glob(filepath.Join(x.Root, dirName, name, "*.zoekt"))
		for _, sh := range shards {
			f, err := os.Open(sh)
			if err != nil {
				return nil, err
			}
			inf, err := index.NewIndexFile(f)
			if err != nil {
				return nil, err
			}
			s, err := index.NewSearcher(inf)
			if err != nil {
				inf.Close()
				return nil, err
			}
			if err := run(s, func(p string) bool { return fresh[p] }); err != nil {
				return nil, err
			}
		}
	}
	if len(live) > 0 {
		b, err := index.NewShardBuilder(&zoekt.Repository{Name: filepath.Base(x.Root)})
		if err != nil {
			return nil, err
		}
		for _, f := range live {
			if src, err := os.ReadFile(x.path(f.path)); err == nil {
				if err := b.AddFile(f.path, src); err != nil {
					return nil, err
				}
			}
		}
		var buf bytes.Buffer
		if err := b.Write(&buf); err != nil {
			return nil, err
		}
		s, err := index.NewSearcher(memFile(buf.Bytes()))
		if err != nil {
			return nil, err
		}
		if err := run(s, func(string) bool { return true }); err != nil {
			return nil, err
		}
	}
	slices.SortStableFunc(res, func(a, b match) int { return cmp.Or(cmp.Compare(b.score, a.score), strings.Compare(a.path, b.path)) })
	for _, m := range res {
		hits = append(hits, m.hits...)
	}
	return hits, nil
}
