package core

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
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

type fileEdge struct {
	from, to string
	n        int
	exact    bool
}

type graph struct {
	gen     string
	defs    map[int64]*Def
	lang    map[string]string
	in, out map[int64][]edge
	files   []fileEdge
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

// cand is a definition with the values that resolve compares.
type cand struct {
	*Def
	fam, dir string
	class    int // see classFunc
}

const (
	classFunc = iota // functions, variables and the like
	classType
	classFile
)

// compare orders candidates by family, class, folder and file. depth = 2 looks only at the first two.
func (c cand) compare(o cand, depth int) int {
	n := cmp.Or(strings.Compare(c.fam, o.fam), c.class-o.class)
	if n == 0 && depth > 2 {
		n = strings.Compare(c.dir, o.dir)
	}
	if n == 0 && depth > 3 {
		n = strings.Compare(c.File, o.File)
	}
	return n
}

// resolver finds the definition of a name. Some names have ten thousand definitions, so it sorts them one time.
type resolver struct {
	byName map[string][]*Def
	lang   map[string]string
	sorted map[string][]cand
	member map[string]map[string]*Def // name, family and class -> type -> its only member with this name, nil = several
}

func (r *resolver) cand(d *Def) cand {
	c := cand{Def: d, fam: family(r.lang[d.File]), dir: "."}
	if i := strings.LastIndexByte(d.File, '/'); i >= 0 {
		c.dir = d.File[:i]
	}
	if d.Kind == "file" {
		c.class = classFile
	} else if isType(d.Kind) {
		c.class = classType
	}
	return c
}

// resolve picks the definition that a name in a file most likely means.
// Same file, then same folder, then the full repository. Several candidates in the closest place
// give an edge only if exactly one is a member of the same type as the user of the name. If not, several = true.
func (r *resolver) resolve(name, file, parent string, call bool) (to *Def, several bool) {
	cs, ok := r.sorted[name]
	if !ok {
		for _, d := range r.byName[name] {
			cs = append(cs, r.cand(d))
		}
		slices.SortFunc(cs, func(a, b cand) int { return a.compare(b, 4) })
		r.sorted[name] = cs
	}
	want := r.cand(&Def{File: file})
	same := func(depth int) []cand {
		from, _ := slices.BinarySearchFunc(cs, want, func(c, w cand) int { return cmp.Or(c.compare(w, depth), 1) })
		to, _ := slices.BinarySearchFunc(cs, want, func(c, w cand) int { return cmp.Or(c.compare(w, depth), -1) })
		return cs[from:to]
	}
	// A call means a function if there is one. If not, it makes a value of a type.
	want.class = classFile
	typed := !call || len(same(2)) == 0
	if want.class = classFunc; typed && call {
		typed = len(same(2)) == 0
	}
	if typed {
		want.class = classType
	}
	for depth := 4; depth > 2; depth-- {
		ds := same(depth)
		if len(ds) == 1 {
			return ds[0].Def, false
		}
		for _, d := range ds {
			if parent != "" && d.Parent == parent {
				if to != nil {
					return nil, true
				}
				to = d.Def
			}
		}
		if len(ds) > 1 {
			return to, to == nil
		}
	}
	all := same(2)
	if len(all) < 2 {
		if len(all) == 1 {
			return all[0].Def, false
		}
		return nil, false
	}
	key := fmt.Sprint(name, "\x00", want.fam, want.class)
	m := r.member[key]
	if m == nil {
		m = map[string]*Def{"": nil}
		for _, d := range all {
			if _, twice := m[d.Parent]; twice {
				m[d.Parent] = nil
			} else {
				m[d.Parent] = d.Def
			}
		}
		r.member[key] = m
	}
	to = m[parent]
	return to, to == nil
}

// graph returns all edges. It stays in memory until the index changes.
func (x *Index) graph(ctx context.Context) (*graph, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	var gen string
	_ = x.db.QueryRowContext(ctx, "SELECT v FROM meta WHERE k='gen'").Scan(&gen)
	if x.g != nil && x.g.gen == gen {
		return x.g, nil
	}
	g, err := x.load(ctx, nil)
	if err != nil {
		return nil, err
	}
	g.gen, x.g = gen, g
	return g, nil
}

// part limits load to the edges from and to one definition.
type part struct{ defs, syms, occs, refs string }

var near = part{
	defs: "WHERE d.name IN (" + namesNear + `) OR d.id IN (SELECT r.def FROM name n JOIN ref r ON r.name=n.id WHERE n.text=:name
		UNION SELECT o.def FROM sym s JOIN occ o ON o.sym=s.id WHERE s.name=:name)`,
	syms: "WHERE name IN (" + namesNear + ")",
	occs: ` AND o.rowid IN (SELECT rowid FROM occ WHERE def>0 AND def=:id
		UNION SELECT o.rowid FROM sym s JOIN occ o ON o.sym=s.id WHERE s.name=:name)`,
	refs: ` AND r.rowid IN (SELECT rowid FROM ref WHERE def>0 AND def=:id
		UNION SELECT r.rowid FROM name n JOIN ref r ON r.name=n.id WHERE n.text=:name)`,
}

const namesNear = `SELECT :name UNION SELECT n.text FROM ref r JOIN name n ON n.id=r.name WHERE r.def>0 AND r.def=:id
	UNION SELECT s.name FROM occ o JOIN sym s ON s.id=o.sym WHERE o.def>0 AND o.def=:id`

// load reads all edges, or only those from and to one definition.
func (x *Index) load(ctx context.Context, only *Def) (*graph, error) {
	var p part
	var args []any
	if only != nil {
		p, args = near, []any{sql.Named("id", only.ID), sql.Named("name", only.Name)}
	}
	g := &graph{defs: map[int64]*Def{}, lang: map[string]string{}, in: map[int64][]edge{}, out: map[int64][]edge{}, unsure: map[int64]int{}, maybe: map[string]int{}}
	// One transaction, so that all queries see the same state.
	tx, err := x.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck // it only reads
	ds, err := queryDefs(ctx, tx, p.defs, args...)
	if err != nil {
		return nil, err
	}
	byName := map[string][]*Def{}
	for i := range ds {
		d := &ds[i]
		g.defs[d.ID] = d
		byName[d.Name] = append(byName[d.Name], d)
	}
	rows, err := tx.QueryContext(ctx, "SELECT path, lang FROM file")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var p, l string
		if err := rows.Scan(&p, &l); err != nil {
			return nil, err
		}
		g.lang[p] = l
	}
	if err := firstErr(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	find := &resolver{byName: byName, lang: g.lang, sorted: map[string][]cand{}, member: map[string]map[string]*Def{}}
	type key struct{ from, to int64 }
	type fkey struct{ from, to string }
	es, fs := map[key]*edge{}, map[fkey]*fileEdge{}
	add := func(file string, from int64, to *Def, n int, exact bool) {
		if to == nil || to.ID == from {
			return
		}
		if from > 0 {
			e := es[key{from, to.ID}]
			if e == nil {
				e = &edge{from: from, to: to.ID}
				es[key{from, to.ID}] = e
			}
			e.n, e.exact = e.n+n, exact
		}
		if file != to.File {
			e := fs[fkey{file, to.File}]
			if e == nil {
				e = &fileEdge{from: file, to: to.File, exact: true}
				fs[fkey{file, to.File}] = e
			}
			e.n, e.exact = e.n+n, e.exact && exact
		}
	}
	symDef, lost, err := symbols(ctx, tx, byName, p.syms, args...)
	if err != nil {
		return nil, err
	}
	type use struct {
		file int64
		name string
	}
	fallback := map[use]bool{} // uses of a lost symbol
	rows, err = tx.QueryContext(ctx, "SELECT f.id, f.path, o.def, o.sym, s.name, count(*) FROM occ o JOIN file f ON f.id=o.file JOIN sym s ON s.id=o.sym WHERE s.path<>'' "+p.occs+" GROUP BY o.file, o.def, o.sym", args...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var file, def, sym int64
		var from, name string
		var n int
		if err := rows.Scan(&file, &from, &def, &sym, &name, &n); err != nil {
			return nil, err
		}
		if lost[sym] {
			fallback[use{file, name}] = true
		}
		add(from, def, symDef[sym], n, true)
	}
	if err := firstErr(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	where := "WHERE f.scip=0"
	if len(fallback) > 0 {
		where = "WHERE 1"
	}
	rows, err = tx.QueryContext(ctx, "SELECT f.id, f.scip, f.path, r.def, n.text, r.call, r.lines FROM ref r JOIN file f ON f.id=r.file JOIN name n ON n.id=r.name "+where+p.refs, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var file, def int64
		var path, name, lines string
		var call, exact bool
		if err := rows.Scan(&file, &exact, &path, &def, &name, &call, &lines); err != nil {
			return nil, err
		}
		if byName[name] == nil || exact && !fallback[use{file, name}] {
			continue
		}
		parent := ""
		if d := g.defs[def]; d != nil {
			if parent = d.Parent; isType(d.Kind) {
				parent = d.Name
			}
		}
		n := strings.Count(lines, ",") + 1
		to, several := find.resolve(name, path, parent, call)
		if several && call {
			g.unsure[def] += n
			g.maybe[name] += n
		}
		add(path, def, to, n, false)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, e := range es {
		g.out[e.from] = append(g.out[e.from], *e)
		g.in[e.to] = append(g.in[e.to], *e)
	}
	for _, m := range []map[int64][]edge{g.in, g.out} {
		for _, l := range m {
			slices.SortFunc(l, func(a, b edge) int {
				return cmp.Or(b.n-a.n, cmp.Compare(a.from, b.from), cmp.Compare(a.to, b.to))
			})
		}
	}
	for _, e := range fs {
		g.files = append(g.files, *e)
	}
	return g, nil
}

// symbol is a SCIP symbol. A stale one is defined in a file that changed after the SCIP run.
type symbol struct {
	id                 int64
	name, parent, path string
	line               int
	stale              bool
}

// find returns the current definition of the symbol. In a changed file the line means nothing,
// so only one single definition with the same name and parent counts.
func (s *symbol) find(sameName []*Def) (best *Def) {
	n := 0
	for _, d := range sameName {
		if d.File != s.path || s.stale && d.Parent != s.parent {
			continue
		}
		n++
		if best == nil || abs(d.Line-s.line) < abs(best.Line-s.line) {
			best = d
		}
	}
	if s.stale && n != 1 {
		return nil
	}
	return best
}

// symbols reads SCIP symbols. The map holds their current definitions. The set `lost` holds the
// symbols whose definition moved away: their uses fall back to the syntax tree.
func symbols(ctx context.Context, q querier, byName map[string][]*Def, where string, a ...any) (def map[int64]*Def, lost map[int64]bool, err error) {
	rows, err := q.QueryContext(ctx, "SELECT id, name, coalesce(parent,''), path, line, stale FROM sym "+where, a...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	def, lost = map[int64]*Def{}, map[int64]bool{}
	for rows.Next() {
		var s symbol
		if err := rows.Scan(&s.id, &s.name, &s.parent, &s.path, &s.line, &s.stale); err != nil {
			return nil, nil, err
		}
		if d := s.find(byName[s.name]); d != nil {
			def[s.id] = d
		} else if s.stale {
			lost[s.id] = true
		}
	}
	return def, lost, rows.Err()
}

func abs(n int) int { return max(n, -n) }

func (g *graph) node(id int64) Node {
	d := g.defs[id]
	return Node{ID: id, Name: d.full(), Kind: d.Kind, File: d.File, Line: d.Line, End: d.End, Lang: g.lang[d.File], In: len(g.in[id]), Out: len(g.out[id])}
}

// Graph returns the folders, files or symbols around focus. An empty focus gives the full repository.
func (x *Index) Graph(ctx context.Context, level, focus string, depth, limit int) (_ *Graph, err error) {
	defer func(t time.Time) { x.record("graph", event{}, t, err) }(time.Now())
	g, err := x.graph(ctx)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 300
	}
	out := &Graph{Root: path.Base(strings.ReplaceAll(x.Root, `\`, "/")), Level: level, Focus: focus, Nodes: []Node{}, Edges: []Edge{}}
	switch level {
	case "dir", "file":
		g.fileGraph(out, level, strings.TrimSuffix(focus, "/"), limit)
		return out, nil
	case "symbol":
	default:
		return nil, fmt.Errorf("level must be dir, file or symbol")
	}
	keep := map[int64]bool{}
	if focus == "" {
		for id, d := range g.defs {
			if d.Kind != "file" && len(g.in[id])+len(g.out[id]) > 0 {
				keep[id] = true
			}
		}
	} else {
		ring, err := x.seeds(ctx, g, focus)
		if err != nil {
			return nil, err
		}
		if len(ring) == 0 {
			return nil, fmt.Errorf("nothing found for %q", focus)
		}
		for _, id := range ring {
			keep[id] = true
		}
		for range min(max(depth, 1), 5) {
			var next []int64
			for _, id := range ring {
				for _, e := range append(slices.Clone(g.out[id]), g.in[id]...) {
					for _, o := range []int64{e.from, e.to} {
						if !keep[o] && len(keep) < limit {
							keep[o] = true
							next = append(next, o)
						} else if !keep[o] {
							out.Truncated = true
						}
					}
				}
			}
			ring = next
		}
	}
	for id := range keep {
		out.Nodes = append(out.Nodes, g.node(id))
	}
	trim(out, limit)
	keep = map[int64]bool{}
	for _, n := range out.Nodes {
		keep[n.ID] = true
	}
	for _, n := range out.Nodes {
		for _, e := range g.out[n.ID] {
			if keep[e.to] {
				out.Edges = append(out.Edges, Edge{e.from, e.to, e.n, e.label()})
			}
		}
	}
	return out, nil
}

func (x *Index) seeds(ctx context.Context, g *graph, focus string) ([]int64, error) {
	var ids []int64
	var id int64
	if _, err := fmt.Sscanf(focus, "id:%d", &id); err == nil {
		if g.defs[id] != nil {
			ids = append(ids, id)
		}
		return ids, nil
	}
	for id, d := range g.defs {
		if d.Kind != "file" && under(d.File, focus) {
			ids = append(ids, id)
		}
	}
	if len(ids) > 0 {
		slices.Sort(ids)
		return ids, nil
	}
	ds, err := x.Lookup(ctx, focus)
	for _, d := range ds {
		if d.Kind != "file" {
			ids = append(ids, d.ID)
		}
	}
	return ids, err
}

func under(file, dir string) bool {
	return dir == "" || file == dir || strings.HasPrefix(file, dir+"/") || dir == "." && !strings.Contains(file, "/")
}

func (g *graph) fileGraph(out *Graph, level, focus string, limit int) {
	type key struct{ a, b string }
	sum, ids := map[key]*fileEdge{}, map[string]int64{}
	unit := func(f string) string {
		if level == "dir" {
			return path.Dir(f)
		}
		return f
	}
	for _, e := range g.files {
		a, b := unit(e.from), unit(e.to)
		if a == b || !under(e.from, focus) && !under(e.to, focus) {
			continue
		}
		s := sum[key{a, b}]
		if s == nil {
			s = &fileEdge{from: a, to: b, exact: true}
			sum[key{a, b}] = s
		}
		s.n, s.exact = s.n+e.n, s.exact && e.exact
	}
	at := map[string]*Node{}
	add := func(name, lang string) *Node {
		if at[name] == nil {
			at[name] = &Node{Name: name, Kind: level, File: name, Lang: lang}
		}
		return at[name]
	}
	for _, f := range sortedKeys(g.lang) { // a folder always gets the same language
		if l := g.lang[f]; l != "" && under(f, focus) {
			add(unit(f), l)
		}
	}
	for _, e := range sum {
		add(e.from, "").Out++
		add(e.to, "").In++
	}
	for _, name := range sortedKeys(at) {
		n := *at[name]
		n.ID = int64(len(out.Nodes) + 1)
		if n.Lang == "" {
			n.Lang = g.lang[name]
		}
		out.Nodes = append(out.Nodes, n)
	}
	trim(out, limit)
	for _, n := range out.Nodes {
		ids[n.Name] = n.ID
	}
	for _, e := range sum {
		if s, t := ids[e.from], ids[e.to]; s > 0 && t > 0 {
			out.Edges = append(out.Edges, Edge{s, t, e.n, edge{exact: e.exact}.label()})
		}
	}
	slices.SortFunc(out.Edges, func(a, b Edge) int { return cmp.Or(cmp.Compare(a.S, b.S), cmp.Compare(a.T, b.T)) })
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
	g, err := x.graph(ctx)
	if err != nil {
		return nil, err
	}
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
		if g.defs[d.ID] != nil && d.Kind != "file" && !seen[d.ID] {
			seen[d.ID] = true
			out = append(out, g.node(d.ID))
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
