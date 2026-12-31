package core

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"runtime"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type edge struct {
	from, to int64
	n        int
	exact    bool
}

func (e edge) label() string {
	if e.exact {
		return "exact"
	}
	return "syntax"
}

// links are the edges from and to some definitions.
type links struct {
	in, out map[int64][]edge
	unsure  map[int64]int  // definition -> calls it makes to a name with several definitions
	maybe   map[string]int // name -> such calls
}

// Node and Edge are the JSON format of the relationship view.
type Node struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
	File string `json:"file"`
	Line int    `json:"line"`
	End  int    `json:"end"`
	Lang string `json:"lang"`
	In   int    `json:"in"`
	Out  int    `json:"out"`
	Part bool   `json:"part,omitempty"` // In and Out have only the edges of this graph
}

// Edge says that S uses T, N times.
type Edge struct {
	S int64  `json:"s"`
	T int64  `json:"t"`
	N int    `json:"n"`
	P string `json:"p"`
}

// Graph is a part of the relationship graph.
type Graph struct {
	Root      string `json:"root"`
	Level     string `json:"level"`
	Focus     string `json:"focus"`
	Truncated bool   `json:"truncated"`
	Old       bool   `json:"old,omitempty"` // from before the last change, see Remap
	Nodes     []Node `json:"nodes"`
	Edges     []Edge `json:"edges"`
}

func family(lang string) string {
	switch lang {
	case "cpp", "asm":
		return "c"
	case "tsx", "javascript":
		return "typescript"
	case "kotlin", "scala":
		return "java"
	}
	return lang
}

// node is a definition in numbers, because a large repository has millions of them. The numbers of text are from web.num.
type node struct {
	at                      int32 // place in web.ids
	name, parent, dir, file int32
	line                    int32
	fam, class              uint8 // see classFunc
}

const (
	classFunc = iota // functions, variables and the like
	classType
)

// compare orders by name, family, class, folder and file. depth = 2 does not look at the last two.
func (a *node) compare(b *node, depth int) int {
	n := cmp.Or(cmp.Compare(a.name, b.name), cmp.Compare(a.fam, b.fam), cmp.Compare(a.class, b.class))
	if n == 0 && depth > 2 {
		n = cmp.Compare(a.dir, b.dir)
	}
	if n == 0 && depth > 3 {
		n = cmp.Compare(a.file, b.file)
	}
	return n
}

// source is a file with definitions or uses.
type source struct {
	dir  int32
	fam  uint8
	def  int64 // see schema
	scip bool
}

// web finds the definition of a name. It holds all definitions, or all with some names.
type web struct {
	num      map[string]int32 // "" = 0
	fams     map[string]uint8
	files    map[int64]source
	ids      []int64 // of definitions, going up
	self     []int32 // for each of ids: the type that code in it belongs to
	nodes    []node  // in the order of compare
	byParent []int32 // places in nodes, in the order of name, family, class and parent
	symDef   map[int64]*node
	lost     map[int64]bool // symbols whose definition moved away: their uses fall back to the syntax tree
	fallback map[fileName]bool
}

type fileName struct {
	file int64
	name string
}

func (g *web) number(s string) int32 {
	n, ok := g.num[s]
	if !ok {
		n = int32(len(g.num))
		g.num[s] = n
	}
	return n
}

func newWeb() *web {
	return &web{num: map[string]int32{"": 0}, fams: map[string]uint8{}, files: map[int64]source{},
		symDef: map[int64]*node{}, lost: map[int64]bool{}, fallback: map[fileName]bool{}}
}

const inList = " IN (SELECT value FROM json_each(?))"

func jsonList[T any](ids []T) string {
	b, _ := json.Marshal(ids)
	return string(b)
}

// readFiles needs a condition for the table file.
func (g *web) readFiles(ctx context.Context, q querier, where string, a ...any) error {
	return each(ctx, q, func(rows *sql.Rows) error {
		var id int64
		var p, lang string
		var f source
		if err := rows.Scan(&id, &p, &lang, &f.def, &f.scip); err != nil {
			return err
		}
		lang = family(lang)
		if _, ok := g.fams[lang]; !ok {
			g.fams[lang] = uint8(len(g.fams))
		}
		f.dir, f.fam = g.number(path.Dir(p)), g.fams[lang]
		g.files[id] = f
		return nil
	}, "SELECT id, path, lang, def, scip FROM file "+where, a...)
}

// readDefs needs a condition for the table def, and all their files. It comes one time.
func (g *web) readDefs(ctx context.Context, q querier, where string, a ...any) error {
	if err := each(ctx, q, func(rows *sql.Rows) error {
		var id, file int64
		var name, parent, kind string
		var line int32
		if err := rows.Scan(&id, &file, &name, &parent, &kind, &line); err != nil {
			return err
		}
		n := node{at: int32(len(g.ids)), name: g.number(name), parent: g.number(parent), file: int32(file), line: line}
		n.dir, n.fam = g.files[file].dir, g.files[file].fam
		self := n.parent
		if isType(kind) {
			n.class, self = classType, n.name
		}
		g.ids, g.self, g.nodes = append(g.ids, id), append(g.self, self), append(g.nodes, n)
		return nil
	}, "SELECT id, file, name, parent, kind, line FROM def WHERE kind<>'file' "+where+" ORDER BY id", a...); err != nil {
		return err
	}
	g.sort()
	return nil
}

func (g *web) sort() {
	slices.SortFunc(g.nodes, func(a, b node) int { return a.compare(&b, 4) })
	g.byParent = make([]int32, len(g.nodes))
	for i := range g.byParent {
		g.byParent[i] = int32(i)
	}
	slices.SortFunc(g.byParent, func(i, j int32) int {
		return cmp.Or(g.nodes[i].compare(&g.nodes[j], 2), cmp.Compare(g.nodes[i].parent, g.nodes[j].parent))
	})
}

func each(ctx context.Context, q querier, f func(*sql.Rows) error, query string, a ...any) error {
	rows, err := q.QueryContext(ctx, query, a...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := f(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// at gives the place of a definition in ids, or -1.
func (g *web) at(id int64) int32 {
	if i, ok := slices.BinarySearch(g.ids, id); ok {
		return int32(i)
	}
	return -1
}

func (g *web) same(want *node, depth int) []node {
	from := sort.Search(len(g.nodes), func(i int) bool { return g.nodes[i].compare(want, depth) >= 0 })
	n := sort.Search(len(g.nodes)-from, func(i int) bool { return g.nodes[from+i].compare(want, depth) > 0 })
	return g.nodes[from : from+n]
}

// resolve picks the definition that a name in a file most likely means.
// Same file, then same folder, then the full repository. Several candidates in the closest place
// give an edge only if exactly one is a member of the same type as the user of the name. If not, several = true.
func (g *web) resolve(name int32, file int64, parent int32, call bool) (to *node, several bool) {
	f := g.files[file]
	want := &node{name: name, dir: f.dir, file: int32(file), fam: f.fam}
	// A call means a function if there is one. If not, it makes a value of a type.
	if !call || len(g.same(want, 2)) == 0 {
		want.class = classType
	}
	for depth := 4; depth > 2; depth-- {
		ds := g.same(want, depth)
		if len(ds) == 1 {
			return &ds[0], false
		}
		for i := range ds {
			if parent != 0 && ds[i].parent == parent {
				if to != nil {
					return nil, true
				}
				to = &ds[i]
			}
		}
		if len(ds) > 1 {
			return to, to == nil
		}
	}
	all := g.same(want, 2)
	if len(all) < 2 {
		if len(all) == 1 {
			return &all[0], false
		}
		return nil, false
	}
	// Some names have ten thousand definitions, so this does not look at each.
	want.parent = parent
	diff := func(i int) int {
		n := &g.nodes[g.byParent[i]]
		return cmp.Or(n.compare(want, 2), cmp.Compare(n.parent, parent))
	}
	i := sort.Search(len(g.byParent), func(i int) bool { return diff(i) >= 0 })
	if parent != 0 && i < len(g.byParent) && diff(i) == 0 && (i+1 == len(g.byParent) || diff(i+1) != 0) {
		return &g.nodes[g.byParent[i]], false
	}
	return nil, true
}

// symbols finds the current definition of each SCIP symbol. In a file that changed after the SCIP run the line means nothing,
// so only one single definition with the same name and parent counts.
func (g *web) symbols(ctx context.Context, q querier, where string, a ...any) error {
	return each(ctx, q, func(rows *sql.Rows) error {
		var id, file int64
		var name, parent string
		var line int32
		var stale bool
		if err := rows.Scan(&id, &name, &parent, &file, &line, &stale); err != nil {
			return err
		}
		var best *node
		n, num := 0, g.num[name] // 0 is the empty name, and no definition has it
		of, known := g.num[parent]
		for i := sort.Search(len(g.nodes), func(i int) bool { return g.nodes[i].name >= num }); i < len(g.nodes) && g.nodes[i].name == num; i++ {
			d := &g.nodes[i]
			if int64(d.file) != file || stale && (!known || d.parent != of) {
				continue
			}
			n++
			if best == nil || abs(d.line-line) < abs(best.line-line) {
				best = d
			}
		}
		if best != nil && (!stale || n == 1) {
			g.symDef[id] = best
		} else if stale {
			g.lost[id] = true
		}
		return nil
	}, "SELECT s.id, s.name, coalesce(s.parent,''), coalesce((SELECT id FROM file WHERE path=s.path),0), s.line, s.stale FROM sym s "+where, a...)
}

// occ is the number of uses of a SCIP symbol in one definition.
type occ struct {
	file, def, sym int64
	name           string
	n              int
}

func readOccs(ctx context.Context, q querier, f func(occ), where string, a ...any) error {
	return each(ctx, q, func(rows *sql.Rows) error {
		var o occ
		err := rows.Scan(&o.file, &o.def, &o.sym, &o.name, &o.n)
		f(o)
		return err
	}, "SELECT o.file, o.def, o.sym, s.name, count(*) FROM occ o JOIN sym s ON s.id=o.sym WHERE s.path<>'' "+where+" GROUP BY o.file, o.def, o.sym", a...)
}

// found gets an edge. from = -1: the use is outside of all definitions.
type found func(file int64, from int32, to *node, n int, exact bool)

// exact gives the edge of SCIP data. All of them come before the first call of syntax.
func (g *web) exact(o occ, f found) {
	if g.lost[o.sym] {
		g.fallback[fileName{o.file, o.name}] = true
	}
	if from, to := g.at(o.def), g.symDef[o.sym]; to != nil && to.at != from {
		f(o.file, from, to, o.n, true)
	}
}

// syntax gives the edge of a use. several = it is a call, and nothing tells which definition it means.
func (g *web) syntax(u *use, f found) (several bool) {
	file, ok := g.files[u.file]
	if !ok || file.scip && !g.fallback[fileName{u.file, u.name}] {
		return false
	}
	name, ok := g.num[u.name]
	if !ok {
		return false
	}
	from, parent := g.at(file.id(u)), int32(0)
	if from >= 0 {
		parent = g.self[from]
	}
	to, several := g.resolve(name, u.file, parent, u.call)
	if to != nil && to.at != from {
		f(u.file, from, to, u.n(), false)
	}
	return several && u.call
}

// id is the definition that has the use, 0 = none.
func (s source) id(u *use) int64 {
	if u.def == 0 {
		return 0
	}
	return s.def + int64(u.def) - 1
}

// near reads the edges from and to some definitions. With only, it reads the edges from them to definitions with these names.
func (x *Index) near(ctx context.Context, ds []Def, only map[string]bool) (*links, error) {
	// One transaction, so that all queries see the same state.
	tx, err := x.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck // it only reads
	mine, names := map[int64]bool{}, map[string]bool{}
	for _, d := range ds {
		mine[d.ID] = true
		names[d.Name] = only == nil
	}
	us, err := x.usesIn(ctx, tx, ds, mine)
	if err != nil {
		return nil, err
	}
	occs := map[[3]int64]occ{}
	keep := func(o occ) { occs[[3]int64{o.file, o.def, o.sym}] = o }
	for id := range mine {
		if err := readOccs(ctx, tx, keep, "AND o.def>0 AND o.def=?", id); err != nil {
			return nil, err
		}
	}
	if only != nil {
		us = slices.DeleteFunc(us, func(u use) bool { return !only[u.name] })
		maps.DeleteFunc(occs, func(_ [3]int64, o occ) bool { return !only[o.name] })
	}
	own := len(us)
	for n, all := range names {
		if !all {
			continue
		}
		if err := firstErr(x.uses(ctx, tx, n, func(u use) { us = append(us, u) }), readOccs(ctx, tx, keep, "AND s.name=?", n)); err != nil {
			return nil, err
		}
	}

	g := newWeb()
	var files, defs []int64
	for _, u := range us {
		names[u.name] = true
		files = append(files, u.file)
	}
	if err := g.readFiles(ctx, tx, "WHERE id"+inList, jsonList(slices.Compact(files))); err != nil {
		return nil, err
	}
	for i := range us {
		if f, ok := g.files[us[i].file]; ok {
			defs = append(defs, f.id(&us[i]))
		}
	}
	for _, o := range occs {
		names[o.name] = true
		defs = append(defs, o.def)
	}
	for n := range names { // a list in JSON cannot hold a name that is not UTF-8
		if err := each(ctx, tx, func(rows *sql.Rows) error {
			defs = append(defs, 0)
			return rows.Scan(&defs[len(defs)-1])
		}, "SELECT id FROM def WHERE name=?", n); err != nil {
			return nil, err
		}
	}
	list := jsonList(defs)
	if err := firstErr(g.readFiles(ctx, tx, "WHERE id IN (SELECT file FROM def WHERE id"+inList+")", list), g.readDefs(ctx, tx, "AND id"+inList, list)); err != nil {
		return nil, err
	}
	for n := range names {
		if err := g.symbols(ctx, tx, "WHERE s.name=?", n); err != nil {
			return nil, err
		}
	}

	l := &links{in: map[int64][]edge{}, out: map[int64][]edge{}, unsure: map[int64]int{}, maybe: map[string]int{}}
	es := map[[2]int64]*edge{}
	add := func(_ int64, from int32, to *node, n int, exact bool) {
		if from < 0 {
			return
		}
		k := [2]int64{g.ids[from], g.ids[to.at]}
		if es[k] == nil {
			es[k] = &edge{from: k[0], to: k[1]}
		}
		es[k].n, es[k].exact = es[k].n+n, exact
	}
	for _, o := range occs {
		g.exact(o, add)
	}
	for i := range us {
		u := &us[i]
		id := g.files[u.file].id(u)
		if i >= own && mine[id] {
			continue // it is in the first part too
		}
		if g.syntax(u, add) {
			l.unsure[id] += u.n()
			l.maybe[u.name] += u.n()
		}
	}
	for _, e := range es {
		l.out[e.from] = append(l.out[e.from], *e)
		l.in[e.to] = append(l.in[e.to], *e)
	}
	for _, m := range []map[int64][]edge{l.in, l.out} {
		for _, es := range m {
			slices.SortFunc(es, func(a, b edge) int {
				return cmp.Or(b.n-a.n, cmp.Compare(a.from, b.from), cmp.Compare(a.to, b.to))
			})
		}
	}
	return l, nil
}

// usesIn parses the files of ds again, because the index does not hold what a definition uses.
func (x *Index) usesIn(ctx context.Context, q querier, ds []Def, mine map[int64]bool) (us []use, err error) {
	type job struct {
		path, lang string
		id, hash   int64
		first      int64 // definition
	}
	jobs := map[string]job{}
	for _, d := range ds {
		if _, ok := jobs[d.File]; ok {
			continue
		}
		j := job{path: d.File}
		if err := each(ctx, q, func(rows *sql.Rows) error { return rows.Scan(&j.id, &j.lang, &j.hash, &j.first) },
			"SELECT id, lang, hash, def FROM file WHERE path=?", d.File); err != nil {
			return nil, err
		}
		jobs[d.File] = j
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, runtime.GOMAXPROCS(0))
	for _, j := range jobs {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			src, e := os.ReadFile(x.path(j.path))
			if e == nil && hash(src) != j.hash {
				e = fmt.Errorf("%s changed a moment ago; ask again", j.path)
				for _, i := range x.parts() {
					_, _ = i.db.ExecContext(ctx, "UPDATE file SET mtime=-1 WHERE id=?", j.id) // the next update reads it, also when its time is the same
				}
				x.torn.Store(true)
			}
			var refs []Ref
			if e == nil {
				_, refs, e = parse(j.lang, src)
			}
			mu.Lock()
			defer mu.Unlock()
			err = firstErr(err, e)
			for _, r := range refs {
				if r.Def >= 0 && mine[j.first+int64(r.Def)] {
					us = append(us, use{name: r.Name, file: j.id, def: r.Def + 1, call: r.Call, at: packLines(r.Lines)})
				}
			}
		})
	}
	wg.Wait()
	return us, err
}

func abs(n int32) int32 { return max(n, -n) }

const (
	maxTop   = 2000 // definitions in the stored map
	slowEdit = 2000 // ms: a map that takes longer stays until the user wants a new one
)

type link struct {
	s, t  int64
	n     int
	exact bool
}

// Remap makes the stored map again after a change.
func (x *Index) Remap(ctx context.Context) error {
	_, err := x.mapped(ctx, true)
	return err
}

// mapped makes the stored map when there is none, or after a change. old = true: it is from before the last change.
// The map has the edges between files, and the definitions with the most connections.
func (x *Index) mapped(ctx context.Context, fresh bool) (old bool, err error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	start := time.Now()
	tx, err := x.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, err
	}
	defer tx.Rollback() //nolint:errcheck // it only reads
	var gen, has string
	var ms int64
	genOf := "SELECT v FROM meta WHERE k='gen'"
	if x.own != nil {
		genOf = "SELECT coalesce((" + genOf + "),0)||'.'||v FROM base.meta WHERE k='gen'"
	}
	_ = tx.QueryRowContext(ctx, "SELECT ("+genOf+"), v FROM meta WHERE k='map'").Scan(&gen, &has)
	if _, err := fmt.Sscan(has, &has, &ms); err == nil && (has == gen || ms > slowEdit && !fresh) {
		return has != gen, nil
	}
	_ = tx.QueryRowContext(ctx, genOf).Scan(&gen)

	defer debug.SetGCPercent(debug.SetGCPercent(30)) // most of the memory stays in use to the end
	g := newWeb()
	var n int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM def").Scan(&n); err != nil {
		return false, err
	}
	g.ids, g.self, g.nodes = make([]int64, 0, n), make([]int32, 0, n), make([]node, 0, n)
	if err := firstErr(g.readFiles(ctx, tx, ""), g.readDefs(ctx, tx, ""), g.symbols(ctx, tx, "")); err != nil {
		return false, err
	}
	used, uses := make([]int32, len(g.ids)), make([]int32, len(g.ids)) // edges to and from each definition
	var mu sync.Mutex
	var ls []link
	seen := map[[2]int32]bool{} // only SCIP data can give an edge two times
	// collect gives a function for the uses of some files, and one for the end of them.
	collect := func() (found, func()) {
		sum := map[[3]int64]int{}
		return func(file int64, from int32, to *node, n int, exact bool) {
				if from >= 0 {
					k, twice := [2]int32{from, to.at}, false
					if g.files[file].scip {
						mu.Lock()
						twice, seen[k] = seen[k], true
						mu.Unlock()
					}
					if !twice {
						atomic.AddInt32(&uses[from], 1)
						atomic.AddInt32(&used[to.at], 1)
					}
				}
				if file != int64(to.file) {
					k := [3]int64{file, int64(to.file), 0}
					if exact {
						k[2] = 1
					}
					sum[k] += n
				}
			}, func() {
				mu.Lock()
				defer mu.Unlock()
				for k, n := range sum {
					ls = append(ls, link{k[0], k[1], n, k[2] == 1})
				}
			}
	}
	add, end := collect()
	var occs []occ
	if err := readOccs(ctx, tx, func(o occ) { g.exact(o, add); occs = append(occs, o) }, ""); err != nil {
		return false, err
	}
	end()
	work := make(chan [][]byte)
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for bs := range work {
				add, end := collect()
				for _, b := range bs {
					decode(b, "", func(u use) { g.syntax(&u, add) })
				}
				end()
			}
		})
	}
	var bs [][]byte
	last := int64(0)
	err = x.blocks(ctx, tx, func(seg int64, b []byte) error { // all uses of a file are in one segment
		if seg != last && len(bs) > 0 {
			work <- bs
			bs = nil
		}
		last, bs = seg, append(bs, b)
		return nil
	}, "SELECT seg, data FROM IN.post ORDER BY rowid")
	work <- bs
	close(work)
	wg.Wait()
	if err != nil {
		return false, err
	}

	var top []int32
	for i := range g.ids {
		if used[i]+uses[i] > 0 {
			top = append(top, int32(i))
		}
	}
	slices.SortFunc(top, func(a, b int32) int { return cmp.Or(cmp.Compare(used[b]+uses[b], used[a]+uses[a]), cmp.Compare(a, b)) })
	top = top[:min(len(top), maxTop)]
	in, list := map[int32]bool{}, []int64{}
	for _, i := range top {
		in[i], list = true, append(list, g.ids[i])
	}
	hops := map[[2]int32]*link{}
	hop := func(_ int64, from int32, to *node, n int, exact bool) {
		if from < 0 || !in[from] || !in[to.at] {
			return
		}
		k := [2]int32{from, to.at}
		if hops[k] == nil {
			hops[k] = &link{s: g.ids[from], t: g.ids[to.at]}
		}
		hops[k].n, hops[k].exact = hops[k].n+n, exact
	}
	for _, o := range occs {
		g.exact(o, hop)
	}
	ds, err := queryDefs(ctx, tx, "WHERE d.id"+inList, jsonList(list))
	if err != nil {
		return false, err
	}
	var fs [][]any // from the same state as the links
	if err := each(ctx, tx, func(rows *sql.Rows) error {
		var id int64
		var p, lang string
		err := rows.Scan(&id, &p, &lang)
		fs = append(fs, []any{id, p, lang})
		return err
	}, "SELECT id, path, lang FROM file"); err != nil {
		return false, err
	}
	names := map[string]bool{}
	for _, d := range ds {
		names[d.Name] = true
	}
	for n := range names {
		if err := x.uses(ctx, tx, n, func(u use) { g.syntax(&u, hop) }); err != nil {
			return false, err
		}
	}
	_ = tx.Rollback()
	ms = time.Since(start).Milliseconds() // without the wait for other processes
	unlock, err := x.lock(ctx, true)
	if err != nil {
		return false, err
	}
	defer unlock()
	if tx, err = x.parts()[0].db.BeginTx(ctx, nil); err != nil { // without a lock on the full index
		return false, err
	}
	defer tx.Rollback() //nolint:errcheck // no effect after a commit
	if _, err := tx.Exec("DELETE FROM mapfile; DELETE FROM link; DELETE FROM top; DELETE FROM hop"); err != nil {
		return false, err
	}
	insert := func(table string, n int, row func(i int) []any) error {
		st, err := tx.Prepare("INSERT INTO " + table)
		for i := 0; err == nil && i < n; i++ {
			_, err = st.Exec(row(i)...)
		}
		return err
	}
	hs := slices.Collect(maps.Values(hops))
	if err := firstErr(
		insert("mapfile VALUES(?,?,?)", len(fs), func(i int) []any { return fs[i] }),
		insert("link VALUES(?,?,?,?)", len(ls), func(i int) []any { return []any{ls[i].s, ls[i].t, ls[i].n, ls[i].exact} }),
		insert("hop VALUES(?,?,?,?)", len(hs), func(i int) []any { return []any{hs[i].s, hs[i].t, hs[i].n, hs[i].exact} }),
		insert("top VALUES(?,?,?)", len(top), func(i int) []any { return []any{g.ids[top[i]], used[top[i]], uses[top[i]]} }),
		insert("meta VALUES('map',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v", 1, func(int) []any { return []any{fmt.Sprint(gen, " ", ms)} }),
	); err != nil {
		return false, err
	}
	return false, tx.Commit()
}

// Graph returns the folders, files or symbols around focus. An empty focus gives the full repository.
func (x *Index) Graph(ctx context.Context, level, focus string, depth, limit int) (_ *Graph, err error) {
	defer func(t time.Time) { x.record("graph", event{}, t, err) }(time.Now())
	if limit <= 0 {
		limit = 300
	}
	root := x.full().Root
	if x.tree {
		root = x.Root
	}
	out := &Graph{Root: path.Base(strings.ReplaceAll(root, `\`, "/")), Level: level, Focus: focus, Nodes: []Node{}, Edges: []Edge{}}
	if !slices.Contains([]string{"dir", "file", "symbol"}, level) {
		return nil, fmt.Errorf("level must be dir, file or symbol")
	}
	if level == "symbol" && focus != "" {
		return out, x.around(ctx, out, depth, limit)
	}
	if out.Old, err = x.mapped(ctx, false); err != nil {
		return nil, err
	}
	if level != "symbol" {
		return out, x.fileGraph(ctx, out, strings.TrimSuffix(focus, "/"), limit)
	}
	tops := map[int64][2]int{}
	if err := each(ctx, x.db, func(rows *sql.Rows) error {
		var id int64
		var n [2]int
		err := rows.Scan(&id, &n[0], &n[1])
		tops[id] = n
		return err
	}, "SELECT def, used, uses FROM top"); err != nil {
		return nil, err
	}
	ds, err := x.defs(ctx, "WHERE d.id"+inList, jsonList(slices.Collect(maps.Keys(tops))))
	if err != nil {
		return nil, err
	}
	for _, d := range ds {
		n := d.node()
		n.In, n.Out = tops[d.ID][0], tops[d.ID][1]
		out.Nodes = append(out.Nodes, n)
	}
	out.Truncated = len(out.Nodes) >= maxTop // the map has no more
	trim(out, limit)
	shown := map[int64]bool{}
	for _, n := range out.Nodes {
		shown[n.ID] = true
	}
	return out, each(ctx, x.db, func(rows *sql.Rows) error {
		var e edge
		err := rows.Scan(&e.from, &e.to, &e.n, &e.exact)
		if shown[e.from] && shown[e.to] {
			out.Edges = append(out.Edges, Edge{e.from, e.to, e.n, e.label()})
		}
		return err
	}, "SELECT s, t, n, exact FROM hop")
}

// around adds the symbols around the focus of g. It is always current, because it does not use the stored map.
func (x *Index) around(ctx context.Context, g *Graph, depth, limit int) error {
	ring, err := x.seeds(ctx, g, max(limit, maxTop))
	if err != nil {
		return err
	}
	if len(ring) == 0 {
		return fmt.Errorf("nothing found for %q", g.Focus)
	}
	keep, full := map[int64]Def{}, map[int64]bool{}
	for _, d := range ring {
		keep[d.ID] = d
	}
	es := map[[2]int64]edge{}
	in, out := map[int64]int{}, map[int64]int{}
	for range min(max(depth, 1), 5) {
		l, err := x.near(ctx, ring, nil)
		if err != nil {
			return err
		}
		var next []int64
		for _, d := range ring {
			full[d.ID], in[d.ID], out[d.ID] = true, len(l.in[d.ID]), len(l.out[d.ID])
			for _, e := range slices.Concat(l.out[d.ID], l.in[d.ID]) {
				es[[2]int64{e.from, e.to}] = e
				for _, o := range []int64{e.from, e.to} {
					if _, ok := keep[o]; ok {
						continue
					}
					if len(keep) >= limit {
						g.Truncated = true
						continue
					}
					keep[o] = Def{}
					next = append(next, o)
				}
			}
		}
		if ring, err = x.defs(ctx, "WHERE d.id"+inList+" ORDER BY d.id", jsonList(next)); err != nil {
			return err
		}
		for _, d := range ring {
			keep[d.ID] = d
		}
	}
	// The symbols of the last step: only the edges to symbols of this graph.
	names := map[string]bool{}
	for _, d := range keep {
		names[d.Name] = true
	}
	l, err := x.near(ctx, ring, names)
	if err != nil {
		return err
	}
	for _, list := range l.out {
		for _, e := range list {
			es[[2]int64{e.from, e.to}] = e
		}
	}
	for id, d := range keep {
		n := d.node()
		n.In, n.Out, n.Part = in[id], out[id], !full[id]
		g.Nodes = append(g.Nodes, n)
	}
	trim(g, limit)
	shown := map[int64]bool{}
	for _, n := range g.Nodes {
		shown[n.ID] = true
	}
	for _, e := range es {
		if shown[e.from] && shown[e.to] {
			g.Edges = append(g.Edges, Edge{e.from, e.to, e.n, e.label()})
		}
	}
	slices.SortFunc(g.Edges, func(a, b Edge) int { return cmp.Or(cmp.Compare(a.S, b.S), cmp.Compare(a.T, b.T)) })
	return nil
}

// seeds are the definitions that the focus means: an id, a file or folder, or a name.
func (x *Index) seeds(ctx context.Context, g *Graph, limit int) ([]Def, error) {
	var id int64
	if _, err := fmt.Sscanf(g.Focus, "id:%d", &id); err == nil {
		return x.defs(ctx, "WHERE d.kind<>'file' AND d.id=?", id)
	}
	ds, err := x.defs(ctx, `WHERE d.kind<>'file' AND d.file IN (SELECT id FROM file WHERE path=?1 OR substr(path,1,length(?1)+1)=?1||'/' OR ?1='.' AND instr(path,'/')=0)
		ORDER BY d.id LIMIT ?2`, g.Focus, limit+1)
	if err != nil || len(ds) > 0 {
		g.Truncated = len(ds) > limit
		return ds[:min(len(ds), limit)], err
	}
	ds, err = x.Lookup(ctx, g.Focus)
	return slices.DeleteFunc(ds, func(d Def) bool { return d.Kind == "file" }), err
}

func (d *Def) node() Node {
	return Node{ID: d.ID, Name: d.full(), Kind: d.Kind, File: d.File, Line: d.Line, End: d.End, Lang: d.lang}
}

func under(file, dir string) bool {
	return dir == "" || file == dir || strings.HasPrefix(file, dir+"/") || dir == "." && !strings.Contains(file, "/")
}

// fileGraph adds the files or folders of the stored map.
func (x *Index) fileGraph(ctx context.Context, out *Graph, focus string, limit int) error {
	type unit struct {
		name string
		near bool // under the focus
	}
	tx, err := x.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true}) // another process can replace the map
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // it only reads
	units, langs := map[int64]unit{}, map[string]string{}
	at := map[string]*Node{}
	add := func(name, lang string) *Node {
		if at[name] == nil {
			at[name] = &Node{Name: name, Kind: out.Level, File: name, Lang: lang}
		}
		return at[name]
	}
	if err := each(ctx, tx, func(rows *sql.Rows) error { // in this order, a folder always gets the same language
		var id int64
		var u unit
		var lang string
		if err := rows.Scan(&id, &u.name, &lang); err != nil {
			return err
		}
		langs[u.name], u.near = lang, under(u.name, focus)
		if out.Level == "dir" {
			u.name = path.Dir(u.name)
		}
		if units[id] = u; lang != "" && u.near {
			add(u.name, lang)
		}
		return nil
	}, "SELECT id, path, lang FROM mapfile ORDER BY path"); err != nil {
		return err
	}
	type key struct{ s, t string }
	sum := map[key]*link{}
	if err := each(ctx, tx, func(rows *sql.Rows) error {
		var l link
		if err := rows.Scan(&l.s, &l.t, &l.n, &l.exact); err != nil {
			return err
		}
		a, b := units[l.s], units[l.t]
		if a.name == b.name || !a.near && !b.near {
			return nil
		}
		s := sum[key{a.name, b.name}]
		if s == nil {
			s = &link{exact: true}
			sum[key{a.name, b.name}] = s
		}
		s.n, s.exact = s.n+l.n, s.exact && l.exact
		return nil
	}, "SELECT s, t, n, exact FROM link"); err != nil {
		return err
	}
	for k := range sum {
		add(k.s, "").Out++
		add(k.t, "").In++
	}
	for _, name := range sortedKeys(at) {
		n := *at[name]
		n.ID = int64(len(out.Nodes) + 1)
		if n.Lang == "" {
			n.Lang = langs[name]
		}
		out.Nodes = append(out.Nodes, n)
	}
	trim(out, limit)
	ids := map[string]int64{}
	for _, n := range out.Nodes {
		ids[n.Name] = n.ID
	}
	for k, l := range sum {
		if s, t := ids[k.s], ids[k.t]; s > 0 && t > 0 {
			out.Edges = append(out.Edges, Edge{s, t, l.n, edge{exact: l.exact}.label()})
		}
	}
	slices.SortFunc(out.Edges, func(a, b Edge) int { return cmp.Or(cmp.Compare(a.S, b.S), cmp.Compare(a.T, b.T)) })
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	slices.Sort(ks)
	return ks
}

// trim keeps the nodes with the most connections.
func trim(g *Graph, limit int) {
	slices.SortFunc(g.Nodes, func(a, b Node) int { return cmp.Or(b.In+b.Out-a.In-a.Out, cmp.Compare(a.ID, b.ID)) })
	if len(g.Nodes) > limit {
		g.Nodes, g.Truncated = g.Nodes[:limit], true
	}
}

// Search returns nodes for the search box of the view.
func (x *Index) Search(ctx context.Context, q string) ([]Node, error) {
	like := strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(q) + "%"
	ds, err := x.defs(ctx, `WHERE d.kind<>'file' AND d.name LIKE ? ESCAPE '\' ORDER BY length(d.name), d.name LIMIT 20`, like)
	if err != nil {
		return nil, err
	}
	if len(ds) < 5 {
		more, err := x.Find(ctx, q, 10)
		if err != nil {
			return nil, err
		}
		ds = append(ds, more...)
	}
	out, seen := []Node{}, map[int64]bool{}
	for _, d := range ds {
		if d.Kind != "file" && !seen[d.ID] {
			seen[d.ID] = true
			n := d.node()
			n.Part = true
			out = append(out, n)
		}
	}
	return out, nil
}

// Source returns the text of one definition. If an edit gave it a new id, file and name find it.
func (x *Index) Source(ctx context.Context, id int64, file, name string) (Def, string, error) {
	ds, err := x.defs(ctx, "WHERE d.id=?", id)
	if err == nil && len(ds) == 0 && file != "" {
		ds, err = x.Lookup(ctx, file+":"+name)
	}
	if err != nil {
		return Def{}, "", err
	}
	if len(ds) == 0 {
		return Def{}, "", errors.New("this definition is gone; reload the graph")
	}
	d := ds[0]
	return d, cut(x.lines(d.File), d.Doc, min(d.End, d.Doc+maxShow-1)), nil
}
