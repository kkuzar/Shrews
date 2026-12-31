package core

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp/syntax"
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

func (x *Index) files(ctx context.Context, where string, a ...any) ([]fileInfo, error) {
	rows, err := x.db.QueryContext(ctx, "SELECT id, path, size, mtime, zok FROM file "+where, a...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []fileInfo
	for rows.Next() {
		var f fileInfo
		if err := rows.Scan(&f.id, &f.path, &f.size, &f.mtime, &f.zok); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// textBuild is a new set of Zoekt shards in its own folder.
type textBuild struct {
	x         *Index
	name, dir string
	b         *index.Builder
	added     map[string]bool
}

func (x *Index) newText() (*textBuild, error) {
	t := &textBuild{x: x, name: fmt.Sprintf("zoekt-%d", time.Now().UnixNano()), added: map[string]bool{}}
	t.dir = filepath.Join(x.dir, t.name)
	// LargeFiles: without it Zoekt silently leaves out files with many different trigrams.
	opts := index.Options{IndexDir: t.dir, DisableCTags: true, SizeMax: maxFileSize, ShardMax: 24 << 20, Parallelism: runtime.GOMAXPROCS(0) / 2, LargeFiles: []string{"**"}, RepositoryDescription: zoekt.Repository{Name: filepath.Base(x.Root)}}
	opts.SetDefaults()
	var err error
	t.b, err = index.NewBuilder(opts)
	return t, err
}

func (t *textBuild) add(d index.Document) error {
	t.added[d.Name] = true
	return t.b.Add(d)
}

func (t *textBuild) abort() {
	t.b.Abort()
	_ = os.RemoveAll(t.dir)
}

// buildText writes all Zoekt shards to a new folder, then switches to it. t = nil: it reads the files itself.
func (x *Index) buildText(ctx context.Context, pr *progress, t *textBuild) error {
	files, err := x.files(ctx, "ORDER BY path")
	if err != nil {
		if t != nil {
			t.abort()
		}
		return err
	}
	if t == nil {
		pr.begin(phaseText, len(files))
		if t, err = x.newText(); err != nil {
			return err
		}
		if err := t.read(ctx, pr, files); err != nil {
			t.abort()
			return err
		}
	}
	pr.begin(phaseTextSave, 0)
	if err := t.b.Finish(); err != nil {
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
	fresh, err := tx.Prepare("UPDATE file SET zok=1 WHERE id=?")
	if err != nil {
		return err
	}
	paths, same := make([]string, len(files)), make([]bool, len(files))
	for i, f := range files {
		paths[i] = f.path
	}
	x.stat(paths, func(i int, st stat) { same[i] = st.size == files[i].size && st.mtime == files[i].mtime })
	for i, f := range files {
		if t.added[f.path] && same[i] { // a file that changed during the build stays live
			if _, err := fresh.Exec(f.id); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec("INSERT INTO meta VALUES('zoekt',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v", t.name); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// This process holds the lock, so all other folders are old.
	for _, o := range listDir(x.dir, "zoekt-*") {
		if o != t.dir {
			_ = os.RemoveAll(o) // Windows can hold a shard open; the next build removes it
		}
	}
	return nil
}

func (t *textBuild) read(ctx context.Context, pr *progress, files []fileInfo) error {
	for part := range slices.Chunk(files, 256) {
		docs := make([]index.Document, len(part))
		errs := make([]error, len(part))
		var wg sync.WaitGroup
		for i, f := range part {
			wg.Go(func() {
				docs[i].Name = f.path
				if docs[i].Content, errs[i] = readSource(t.x.path(f.path), f.size); errs[i] == nil {
					index.DetermineLanguageIfUnknown(&docs[i]) // the slow step of Add
				}
			})
		}
		wg.Wait()
		for i, d := range docs {
			pr.done.Add(1)
			if errs[i] != nil {
				continue // the file stays live, so a later question reads it again
			}
			if err := firstErr(t.add(d), ctx.Err()); err != nil {
				return err
			}
		}
	}
	return nil
}

// shards returns the current shard files.
func (x *Index) shards(ctx context.Context) []string {
	var name string
	if x.db.QueryRowContext(ctx, "SELECT v FROM meta WHERE k='zoekt'").Scan(&name) != nil {
		return nil
	}
	return listDir(filepath.Join(x.dir, name), "*.zoekt")
}

// listDir is filepath.Glob for a folder with any name.
func listDir(dir, pattern string) (out []string) {
	es, _ := os.ReadDir(dir)
	for _, e := range es {
		if systemFile(e.Name()) || e.IsDir() && trashDir(e.Name()) {
			continue
		}
		if ok, _ := filepath.Match(pattern, e.Name()); ok {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out
}

// openShards opens a complete set of shards. Another process can replace them at any moment:
// it changes the name in the database before it deletes the old folder, so an equal list
// before and after proves that the set is complete.
func (x *Index) openShards(ctx context.Context) (ss []zoekt.Searcher, err error) {
	for range 5 {
		names := x.shards(ctx)
		ss, err = nil, nil
		for _, n := range names {
			s, e := openShard(n)
			if e != nil {
				err = fmt.Errorf("cannot read text index %q: %w. Move %q aside and run `shrews index`", n, e, filepath.Dir(n))
				break
			}
			ss = append(ss, s)
		}
		if err == nil && slices.Equal(names, x.shards(ctx)) {
			return ss, nil
		}
		for _, s := range ss {
			s.Close()
		}
	}
	return nil, firstErr(err, errors.New("the text index changes too fast; ask again"))
}

func openShard(name string) (zoekt.Searcher, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	inf, err := index.NewIndexFile(f)
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	s, err := index.NewSearcher(inf)
	if err != nil {
		inf.Close()
	}
	return s, err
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

// textLimit is for the full search. Text such as a.* has no word to look up, so Zoekt must read all files.
var textLimit = 20 * time.Second

// restOfLine makes one match of a line for a pattern of one character, such as `.` or `\w`: Zoekt keeps each match
// in memory, and one for each character of a repository is too much. The lines that match are the same.
func restOfLine(q query.Q) query.Q {
	r, ok := q.(*query.Regexp)
	if !ok || r.Regexp.Op != syntax.OpAnyCharNotNL && r.Regexp.Op != syntax.OpAnyChar && r.Regexp.Op != syntax.OpCharClass {
		return q
	}
	re, err := syntax.Parse(`[^\n]*(?:`+r.RegexpString()+`)`, syntax.Perl)
	if err != nil {
		return q
	}
	c := *r
	c.Regexp = re
	return &c
}

// Text runs a Zoekt query on the shards and, for changed files, on a small index in memory.
// partial = true: textLimit stopped it.
func (x *Index) Text(ctx context.Context, q string) (hits []Hit, partial bool, err error) {
	hits, partial, _, err = x.searchText(ctx, q)
	return hits, partial, err
}

func (x *Index) textParts(ctx context.Context, q query.Q) (hits []Hit, partial bool, err error) {
	q = query.Map(q, restOfLine)
	var hidden map[string]bool
	if x.own != nil {
		if hidden, err = x.hidden(ctx); err != nil {
			return nil, false, err
		}
	}
	for _, i := range x.parts() {
		hs, p, err := i.text(ctx, q)
		if err != nil {
			return nil, false, err
		}
		if i == x.base {
			hs = slices.DeleteFunc(hs, func(h Hit) bool { return hidden[h.Path] })
		}
		hits, partial = append(hits, hs...), partial || p
	}
	return hits, partial, nil
}

func (x *Index) text(ctx context.Context, pq query.Q) (hits []Hit, partial bool, err error) {
	var shards []zoekt.Searcher
	all := x.live
	if all == nil {
		shards, err = x.openShards(ctx)
		if err != nil {
			return nil, false, err
		}
		all, err = x.files(ctx, "") // one query, so each file is in exactly one of the two groups
		if err != nil {
			for _, s := range shards {
				s.Close()
			}
			return nil, false, err
		}
	}
	var live []fileInfo
	fresh := map[string]bool{}
	for _, f := range all {
		if f.zok {
			fresh[f.path] = true
		} else {
			live = append(live, f)
		}
	}
	if len(fresh) > 0 && len(shards) == 0 {
		return nil, false, errors.New("the text index is missing; run `shrews index`")
	}
	type match struct {
		score float64
		path  string
		hits  []Hit
	}
	var res []match
	var mu sync.Mutex
	limited, cancel := context.WithTimeout(ctx, textLimit)
	defer cancel()
	run := func(s zoekt.Searcher, keep func(string) bool) error {
		defer s.Close()
		r, err := s.Search(limited, pq, &zoekt.SearchOptions{ShardMaxMatchCount: 100_000, TotalMaxMatchCount: 100_000})
		if err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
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
	errs, slots := make([]error, len(shards)), make(chan struct{}, max(1, runtime.GOMAXPROCS(0)/2))
	var wg sync.WaitGroup
	for i, s := range shards {
		wg.Go(func() {
			slots <- struct{}{}
			errs[i] = run(s, func(p string) bool { return fresh[p] }) // run closes each shard
			<-slots
		})
	}
	wg.Wait()
	if err := firstErr(errs...); err != nil {
		return nil, false, err
	}
	if len(live) > 0 {
		b, err := index.NewShardBuilder(&zoekt.Repository{Name: filepath.Base(x.Root)})
		if err != nil {
			return nil, false, err
		}
		for _, f := range live {
			if src, err := os.ReadFile(x.path(f.path)); err == nil {
				if err := b.AddFile(f.path, src); err != nil {
					return nil, false, err
				}
			}
		}
		var buf bytes.Buffer
		if err := b.Write(&buf); err != nil {
			return nil, false, err
		}
		s, err := index.NewSearcher(memFile(buf.Bytes()))
		if err != nil {
			return nil, false, err
		}
		if err := run(s, func(string) bool { return true }); err != nil {
			return nil, false, err
		}
	}
	slices.SortStableFunc(res, func(a, b match) int { return cmp.Or(cmp.Compare(b.score, a.score), strings.Compare(a.path, b.path)) })
	for _, m := range res {
		hits = append(hits, m.hits...)
	}
	return hits, limited.Err() != nil, ctx.Err()
}
