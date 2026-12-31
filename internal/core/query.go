package core

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Usage describes the questions. The CLI, the MCP server and `shrews agents` all show this text.
const Usage = `show A B C        source of one or more definitions (Name, Type.Name, file.go:Name, file.go:42); a file path gives its outline
find WORDS        find functions, types and documents by meaning words (BM25)
s QUERY           one regex with spaces, then separate terms on a miss. Invalid regex becomes literal text. Filters: file:PATH -file:PATH lang:go case:yes "exact phrase"
refs NAME         who uses NAME, grouped by file, with the function that holds each use
calls NAME        what NAME calls, and who calls NAME
show NAME -in BRANCH   ask another branch without a checkout; it works with all questions
merge [BRANCH]    what a merge of BRANCH (default: the base branch) breaks: conflicts, changes on both sides, changed functions in use`

// Labels explains how much to trust an answer.
const Labels = `Labels: [exact] = compiler data (SCIP). [syntax] = same name in the syntax tree, can be a different symbol. [text] = text match only.`

const defCols = "d.id, d.name, d.parent, d.kind, d.sig, f.path, f.lang, d.doc, d.line, d.end FROM def d JOIN file f ON f.id=d.file "

func (x *Index) defs(ctx context.Context, where string, a ...any) ([]Def, error) {
	if cond, order, ok := strings.Cut(where, "ORDER BY"); ok && x.own != nil {
		// SQLite uses the indexes under the views only when nothing sorts them.
		return scanDefs(ctx, x.db, "WITH d AS MATERIALIZED (SELECT "+defCols+cond+") SELECT * FROM d ORDER BY "+strings.ReplaceAll(order, "f.path", "d.path"), a...)
	}
	return queryDefs(ctx, x.db, where, a...)
}

func queryDefs(ctx context.Context, q querier, where string, a ...any) ([]Def, error) {
	return scanDefs(ctx, q, "SELECT "+defCols+where, a...)
}

func scanDefs(ctx context.Context, q querier, query string, a ...any) ([]Def, error) {
	rows, err := q.QueryContext(ctx, query, a...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Def
	for rows.Next() {
		var d Def
		if err := rows.Scan(&d.ID, &d.Name, &d.Parent, &d.Kind, &d.Sig, &d.File, &d.lang, &d.Doc, &d.Line, &d.End); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (d *Def) full() string {
	if d.Parent != "" {
		return d.Parent + "." + d.Name
	}
	return d.Name
}

func (d *Def) loc() string { return d.File + ":" + lineRange(d.Line, d.End) }

func lineRange(a, b int) string {
	if a == b {
		return strconv.Itoa(a)
	}
	return fmt.Sprintf("%d-%d", a, b)
}

const lookupLimit = 200

// Lookup finds definitions by Name, Parent.Name, path:Name or path:line.
func (x *Index) Lookup(ctx context.Context, s string) ([]Def, error) {
	file, name, hasFile := cutLast(strings.ReplaceAll(s, "::", "."), ":")
	if !hasFile {
		file, name = "", file
	}
	if line, err := strconv.Atoi(name); err == nil && hasFile {
		ds, err := x.defs(ctx, "WHERE (f.path=? OR f.path LIKE ?) AND d.doc<=? AND d.end>=? ORDER BY f.path=? DESC, length(f.path), f.path, d.end-d.line",
			file, "%/"+file, line, line, file)
		// The innermost definition of each file; the exact path hides the others.
		var out []Def
		for _, d := range ds {
			if len(out) == 0 || out[0].File != file && out[len(out)-1].File != d.File {
				out = append(out, d)
			}
		}
		return out, err
	}
	parent, base, ok := cutLast(name, ".")
	if !ok {
		parent, base = "", parent
	}
	return x.defs(ctx, `WHERE d.name=? AND (?='' OR d.parent=? OR d.parent LIKE ?) AND (?='' OR f.path LIKE ?)
		ORDER BY d.kind='file', d.kind='variable', f.path LIKE '%test%', d.line=d.end, length(f.path), f.path, d.line LIMIT ?`,
		base, parent, parent, "%."+parent, file, "%"+file+"%", lookupLimit)
}

func cutLast(s, sep string) (string, string, bool) {
	if i := strings.LastIndex(s, sep); i > 0 && i < len(s)-1 {
		return s[:i], s[i+1:], true
	}
	return s, "", false
}

// Run answers one question, such as ["show", "Open"]. Args can hold -n LIMIT.
func (x *Index) Run(ctx context.Context, w io.Writer, args []string) error {
	_, err := x.RunStatus(ctx, w, args)
	return err
}

// RunStatus also reports whether at least one requested name or pattern matched.
func (x *Index) RunStatus(ctx context.Context, w io.Writer, args []string) (bool, error) {
	if len(args) == 0 {
		return false, fmt.Errorf("no command. Use:\n%s", Usage)
	}
	m, start := &meter{Writer: w}, time.Now()
	run := func(m *meter) error { return x.run(ctx, m, args) }
	var err error
	if x.own != nil {
		err = x.steady(ctx, m, run)
	} else {
		err = run(m)
	}
	cmd := args[0]
	if cmd == "search" {
		cmd = "s"
	}
	x.record(cmd, event{Tokens: m.n / 4, Miss: m.miss, Cut: m.cut, Exact: m.exact}, start, err)
	return err == nil && m.miss == 0, err
}

func (x *Index) run(ctx context.Context, w *meter, args []string) error {
	fl := flag.NewFlagSet(args[0], flag.ContinueOnError)
	fl.SetOutput(io.Discard)
	n := fl.Int("n", 0, "maximum number of results")
	in := fl.String("in", "", "a different branch")
	var pos []string
	for rest := args[1:]; ; { // flags can stand before or after the words
		if err := fl.Parse(rest); err != nil {
			if strings.HasPrefix(strings.Join(rest, " "), "-file:") || strings.Contains(err.Error(), "not defined") {
				pos, rest = append(pos, rest[len(rest)-len(fl.Args())-1]), fl.Args() // a search term such as -file:test
				continue
			}
			return err
		}
		if fl.NArg() == 0 {
			break
		}
		pos, rest = append(pos, fl.Arg(0)), fl.Args()[1:]
	}
	if args[0] == "merge" && len(pos) < 2 && *in == "" {
		return x.merge(ctx, w, strings.Join(pos, ""), cmp.Or(max(*n, 0), 20))
	}
	if len(pos) == 0 {
		return fmt.Errorf("%s needs an argument. Use:\n%s", args[0], Usage)
	}
	if *in != "" {
		s, err := x.On(ctx, *in)
		if err != nil {
			return err
		}
		defer s.Close()
		return s.steady(ctx, w, func(w *meter) error { return s.answer(ctx, w, args[0], pos, *n) })
	}
	return x.answer(ctx, w, args[0], pos, *n)
}

func (x *Index) answer(ctx context.Context, w *meter, cmd string, pos []string, n int) error {
	limit := func(d int) int {
		if n > 0 {
			return n
		}
		return d
	}
	switch cmd {
	case "s", "search":
		return x.search(ctx, w, strings.Join(pos, " "), limit(30))
	case "find":
		return x.find(ctx, w, strings.Join(pos, " "), limit(8))
	}
	miss := 1
	for i, p := range pos {
		w.miss = 0
		if i > 0 {
			fmt.Fprintln(w)
		}
		var err error
		switch cmd {
		case "show":
			err = x.show(ctx, w, p, n)
		case "refs":
			err = x.refs(ctx, w, p, n)
		case "calls":
			err = x.calls(ctx, w, p, n)
		default:
			return fmt.Errorf("unknown command %q. Use:\n%s", cmd, Usage)
		}
		if err != nil {
			return err
		}
		miss = min(miss, w.miss)
	}
	w.miss = miss
	return nil
}

// summarizeName keeps broad symbol queries short and points to narrower queries.
func summarizeName(w *meter, name string, ds []Def, n int) bool {
	if n > 0 || len(ds) <= 5 || strings.ContainsAny(name, ".:") {
		return false
	}
	var files []string
	counts := map[string]int{}
	for _, d := range ds {
		if counts[d.File] == 0 {
			files = append(files, d.File)
		}
		counts[d.File]++
	}
	w.cut = 1
	prefix := ""
	if len(ds) == lookupLimit {
		prefix = "First "
	}
	fmt.Fprintf(w, "%s%d definitions of %s in %d files:\n", prefix, len(ds), name, len(files))
	for _, file := range files[:min(8, len(files))] {
		fmt.Fprintf(w, "  %s (%d)\n", file, counts[file])
	}
	if len(files) > 8 {
		fmt.Fprintf(w, "  ... %d more files\n", len(files)-8)
	}
	fmt.Fprintf(w, "Use Type.%s, %s:%s, or a file and line. Add -n N for unqualified results.\n", name, files[0], name)
	return true
}

func more(w *meter, shown, total int) {
	if total > shown {
		w.cut = 1
		fmt.Fprintf(w, "(%d of %d shown; use -n %d for more)\n", shown, total, min(total, shown*4))
	}
}

func (x *Index) search(ctx context.Context, w *meter, q string, n int) error {
	hits, partial, note, err := x.searchText(ctx, q)
	if err != nil {
		return err
	}
	if note != "" {
		fmt.Fprintln(w, note)
	}
	if partial {
		defer fmt.Fprintf(w, "stopped after %s: the answer is not complete. Use a longer word, or file: and lang:\n", textLimit)
	}
	if len(hits) == 0 {
		w.miss = 1
		fmt.Fprintln(w, "no match [text]"+x.Note(ctx))
		return nil
	}
	groups := rankText(hits)
	last := ""
	for _, h := range hits[:min(n, len(hits))] {
		if h.Path != last {
			fmt.Fprintln(w, h.Path)
			last = h.Path
		}
		if h.Line > 0 {
			fmt.Fprintf(w, "  %d %s\n", h.Line, short(h.Text))
		}
	}
	more(w, n, len(hits))
	if len(hits) > n {
		fmt.Fprintf(w, "definitions %d, code %d, tests %d, generated %d, docs %d\n", groups[0], groups[1], groups[2], groups[3], groups[4])
	}
	return nil
}

func short(s string) string {
	if r := []rune(s); len(r) > 160 {
		return string(r[:157]) + "..."
	}
	return s
}

var stopWords = strings.Fields("a an the of to for and or in on is it its by with from that this be as at when if are into where how what does do which")

func (x *Index) find(ctx context.Context, w *meter, q string, n int) error {
	ds, err := x.Find(ctx, q, n)
	if err != nil {
		return err
	}
	if len(ds) == 0 {
		w.miss = 1
		fmt.Fprintln(w, "no match"+x.Note(ctx))
	}
	for _, d := range ds {
		fmt.Fprintf(w, "%s %s\n", d.loc(), d.Sig)
	}
	return nil
}

// Find ranks definitions with BM25 over the split words of names, paths, comments and code.
func (x *Index) Find(ctx context.Context, q string, n int) (out []Def, err error) {
	var all [][]Def
	for _, i := range x.parts() {
		ds, err := x.findIn(ctx, i, q, n)
		if err != nil {
			return nil, err
		}
		all = append(all, ds)
	}
	for i := range n { // the scores of two indexes do not compare, so take one of each in turn
		for _, ds := range all {
			if i < len(ds) {
				out = append(out, ds[i])
			}
		}
	}
	return out[:min(n, len(out))], nil
}

// findIn ranks with the words of one part of x.
func (x *Index) findIn(ctx context.Context, part *Index, q string, n int) ([]Def, error) {
	var terms []string
	for _, t := range strings.Fields(split(q)) {
		if !slices.Contains(stopWords, t) {
			terms = append(terms, `"`+t+`"`)
		}
	}
	if len(terms) == 0 {
		return nil, nil
	}
	// Tests repeat the words of the code they test, so they rank lower unless the question is about tests.
	weight := 0.6
	if slices.Contains(terms, `"test"`) || slices.Contains(terms, `"tests"`) {
		weight = 1
	}
	db, _, _ := part.words(ctx)
	for i := 0; db == nil && i < 20; i++ { // another process can be between its two commits
		if fs, err := part.files(ctx, "LIMIT 1"); err != nil || len(fs) == 0 {
			return nil, err
		}
		time.Sleep(50 * time.Millisecond)
		db, _, _ = part.words(ctx)
	}
	if db == nil {
		return nil, errors.New("the words of `find` are missing; run `shrews index`")
	}
	defer db.Close()
	for limit := n*5 + 20; ; limit *= 8 {
		var list []int64
		score := map[int64]float64{}
		if err := each(ctx, db, func(rows *sql.Rows) error {
			var id int64
			var s float64
			err := rows.Scan(&id, &s)
			list, score[id] = append(list, id), s
			return err
		}, "SELECT rowid, bm25(ft,5,2,1) AS s FROM ft WHERE ft MATCH ? ORDER BY s LIMIT ?", strings.Join(terms, " OR "), limit); err != nil {
			return nil, err
		}
		ds, err := x.defs(ctx, "WHERE d.id"+inList, jsonList(list))
		if err != nil {
			return nil, err
		}
		if len(ds) < n && len(list) == limit {
			continue // the best ones are in files that differ
		}
		for _, d := range ds {
			if strings.Contains(strings.ToLower(d.File), "test") {
				score[d.ID] *= weight
			}
		}
		at := map[int64]int{}
		for i, id := range list {
			at[id] = i
		}
		slices.SortFunc(ds, func(a, b Def) int { return cmp.Or(cmp.Compare(score[a.ID], score[b.ID]), at[a.ID]-at[b.ID]) })
		return ds[:min(n, len(ds))], nil
	}
}

func (x *Index) lines(file string) []string {
	b, err := os.ReadFile(x.path(file))
	if err != nil {
		return nil
	}
	if x.own != nil {
		var h int64
		if x.db.QueryRow("SELECT hash FROM file WHERE path=?", file).Scan(&h) == nil && h != hash(b) {
			x.torn.Store(true)
		}
	}
	return strings.Split(string(b), "\n")
}

func cut(ls []string, from, to int) string {
	from, to = max(1, from), min(to, len(ls))
	if from > to {
		return ""
	}
	return strings.Join(ls[from-1:to], "\n")
}

const maxShow = 400

// otherCase changes the case of the first letter of the last name: Index.open -> Index.Open.
func otherCase(name string) string {
	i := strings.LastIndexAny(name, ".:") + 1
	r, n := utf8.DecodeRuneInString(name[i:])
	c := unicode.ToUpper(r)
	if c == r {
		c = unicode.ToLower(r)
	}
	return name[:i] + string(c) + name[i+n:]
}

func (x *Index) inFile(ctx context.Context, file string) ([]Def, error) {
	return x.defs(ctx, "WHERE f.path=? ORDER BY d.line, d.end DESC", file)
}

// showFile answers for the last part of a path. It returns false if no file has it.
func (x *Index) showFile(ctx context.Context, w *meter, name string) (bool, error) {
	fs, err := x.files(ctx, "WHERE substr(path, -length(?1)) = ?1 ORDER BY path LIMIT 11", "/"+strings.TrimPrefix(name, "/"))
	if err != nil || len(fs) == 0 {
		return false, err
	}
	if len(fs) == 1 {
		ds, err := x.inFile(ctx, fs[0].path)
		if err != nil || len(ds) == 0 {
			return false, err
		}
		return true, outline(w, ds)
	}
	fmt.Fprintln(w, "several files have this name:")
	for i, f := range fs {
		if i == 10 {
			fmt.Fprintln(w, "  ...")
			break
		}
		fmt.Fprintln(w, " ", f.path)
	}
	return true, nil
}

func (x *Index) show(ctx context.Context, w *meter, name string, n int) error {
	if ds, err := x.inFile(ctx, strings.TrimPrefix(name, "./")); err != nil {
		return err
	} else if len(ds) > 0 {
		return outline(w, ds)
	}
	ds, err := x.Lookup(ctx, name)
	if err != nil {
		return err
	}
	if len(ds) == 0 {
		if ok, err := x.showFile(ctx, w, name); ok || err != nil {
			return err
		}
	}
	if summarizeName(w, name, ds, n) {
		return nil
	}
	n = cmp.Or(max(n, 0), 3)
	if o := otherCase(name); o != name {
		others, err := x.Lookup(ctx, o)
		if err != nil {
			return err
		}
		if i := slices.IndexFunc(others, func(d Def) bool { return d.Kind != "variable" && d.Kind != "file" }); i >= 0 {
			fmt.Fprintf(w, "also: %s %s\n", others[i].full(), others[i].loc())
		}
	}
	if len(ds) == 0 {
		return x.missing(ctx, w, name)
	}
	for i, d := range ds[:min(n, len(ds))] {
		if i > 0 {
			fmt.Fprintln(w)
		}
		end := min(d.End, d.Doc+maxShow-1)
		from := ""
		if d.Doc < d.Line {
			from = fmt.Sprintf(" (text from line %d)", d.Doc)
		}
		fmt.Fprintf(w, "%s %s %s%s\n%s\n", d.loc(), d.Kind, d.full(), from, cut(x.lines(d.File), d.Doc, end))
		if d.lang == "rust" && d.Kind == "module" && strings.HasSuffix(d.Sig, ";") {
			dir, file := path.Split(d.File)
			if file != "main.rs" && file != "lib.rs" && file != "mod.rs" {
				dir = path.Join(dir, strings.TrimSuffix(file, ".rs"))
			}
			base := path.Join(dir, d.Parent, d.Name)
			var source string
			if x.db.QueryRowContext(ctx, "SELECT path FROM file WHERE path IN (?,?)", base+".rs", base+"/mod.rs").Scan(&source) == nil {
				fmt.Fprintln(w, "module file:", source)
			}
		}
		if end < d.End {
			fmt.Fprintf(w, "(cut at line %d of %d)\n", end, d.End)
		}
	}
	for i, d := range ds[min(n, len(ds)):] {
		if i == 0 {
			fmt.Fprintf(w, "\n%d more with this name:\n", len(ds)-n)
		}
		if i == 10 {
			fmt.Fprintln(w, "  ...")
			break
		}
		fmt.Fprintf(w, "  %s %s\n", d.loc(), d.full())
	}
	return nil
}

func outline(w io.Writer, ds []Def) error {
	fmt.Fprintf(w, "%s\n", ds[0].File)
	var ends []int
	for _, d := range ds {
		for len(ends) > 0 && ends[len(ends)-1] < d.Line {
			ends = ends[:len(ends)-1]
		}
		fmt.Fprintf(w, "%s%s %s\n", strings.Repeat("  ", len(ends)+1), lineRange(d.Line, d.End), d.Sig)
		ends = append(ends, d.End)
	}
	return nil
}

func (x *Index) missing(ctx context.Context, w *meter, name string) error {
	w.miss = 1
	fmt.Fprintf(w, "no definition of %s%s\n", name, x.Note(ctx))
	_, base, ok := cutLast(name, ":")
	if !ok {
		base = name
	}
	if ds, err := x.Find(ctx, base, 5); err == nil && len(ds) > 0 {
		fmt.Fprintln(w, "similar:")
		for _, d := range ds {
			fmt.Fprintf(w, "  %s %s\n", d.loc(), d.Sig)
		}
	}
	return nil
}

// Use is one place that uses a symbol.
type Use struct {
	File, In string // In is the definition that holds the use
	Line     int
	Def      int64
	Call     bool
	Exact    bool
}

// Uses finds the uses of a name: exact ones in files with SCIP data, name matches in the others.
func (x *Index) Uses(ctx context.Context, name string) ([]Use, []Def, error) {
	targets, err := x.Lookup(ctx, name)
	if err != nil {
		return nil, nil, err
	}
	return x.usesFor(ctx, name, targets)
}

func (x *Index) usesFor(ctx context.Context, name string, targets []Def) ([]Use, []Def, error) {
	var uses []Use
	base := name
	if len(targets) > 0 {
		base = targets[0].Name
	} else {
		base = base[strings.LastIndexAny(base, ".:")+1:]
	}
	wanted := map[int64]bool{}
	for _, d := range targets {
		wanted[d.ID] = true
	}
	g := newWeb() // without files, because symbols compares only their numbers
	if err := firstErr(g.readDefs(ctx, x.db, "AND name=?", base), g.symbols(ctx, x.db, "WHERE s.name=?", base)); err != nil {
		return nil, nil, err
	}
	exactAt := map[string]bool{}
	fallback := map[int64]bool{} // files with a use of a symbol whose definition moved away
	rows, err := x.db.QueryContext(ctx, `SELECT o.sym, o.file, f.path, o.line, o.def, coalesce((SELECT name FROM def WHERE id=o.def),''), coalesce((SELECT parent FROM def WHERE id=o.def),'') FROM sym s
		JOIN occ o ON o.sym=s.id JOIN file f ON f.id=o.file WHERE s.name=?`, base)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		u := Use{Exact: true}
		var sym, file int64
		var parent, in string
		if err := rows.Scan(&sym, &file, &u.File, &u.Line, &u.Def, &in, &parent); err != nil {
			return nil, nil, err
		}
		if g.lost[sym] {
			fallback[file] = true
		} else if d := g.symDef[sym]; len(targets) == 0 || d != nil && wanted[g.ids[d.at]] {
			u.In = (&Def{Name: in, Parent: parent}).full()
			uses = append(uses, u)
			exactAt[u.File+":"+strconv.Itoa(u.Line)] = true
		}
	}
	if err := firstErr(rows.Err(), rows.Close()); err != nil {
		return nil, nil, err
	}
	// SCIP does not know each name, for example a local name. Then the syntax tree answers for all files.
	noSCIP := len(uses) == 0 && len(g.symDef) == 0
	list := [][3]int64{} // file, place of the definition, place in us
	var us []use
	if err := x.uses(ctx, x.db, base, func(u use) {
		list = append(list, [3]int64{u.file, int64(u.def), int64(len(us))})
		us = append(us, u)
	}); err != nil {
		return nil, nil, err
	}
	b, err := json.Marshal(list)
	if err != nil {
		return nil, nil, err
	}
	rows, err = x.db.QueryContext(ctx, `WITH u AS (SELECT f.id, f.scip, f.path, r.value->>2 AS at, iif(r.value->>1>0, f.def+r.value->>1-1, 0) AS def FROM json_each(?) r JOIN file f ON f.id=r.value->>0)
		SELECT id, scip, path, at, def, coalesce((SELECT name FROM def WHERE id=u.def),''), coalesce((SELECT parent FROM def WHERE id=u.def),'') FROM u`, string(b))
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var u Use
		var file int64
		var exact bool
		var i int
		var parent, in string
		if err := rows.Scan(&file, &exact, &u.File, &i, &u.Def, &in, &parent); err != nil {
			return nil, nil, err
		}
		if exact && !fallback[file] && !noSCIP {
			continue
		}
		u.In, u.Call = (&Def{Name: in, Parent: parent}).full(), us[i].call
		for _, u.Line = range us[i].lines() {
			if len(exactAt) == 0 || !exactAt[u.File+":"+strconv.Itoa(u.Line)] {
				uses = append(uses, u)
			}
		}
	}
	slices.SortStableFunc(uses, func(a, b Use) int {
		if c := strings.Compare(a.File, b.File); c != 0 {
			return c
		}
		return a.Line - b.Line
	})
	return uses, targets, rows.Err()
}

func (x *Index) refs(ctx context.Context, w *meter, name string, n int) error {
	targets, err := x.Lookup(ctx, name)
	if err != nil {
		return err
	}
	if summarizeName(w, name, targets, n) {
		return nil
	}
	n = cmp.Or(max(n, 0), 60)
	uses, _, err := x.usesFor(ctx, name, targets)
	if err != nil {
		return err
	}
	for i, d := range targets {
		if i == 5 {
			fmt.Fprintf(w, "... %d more definitions\n", len(targets)-i)
			break
		}
		fmt.Fprintf(w, "def %s %s\n", d.loc(), d.Sig)
	}
	if len(uses) == 0 {
		word := name[strings.LastIndexAny(name, ".:")+1:]
		hits, _, err := x.Text(ctx, `case:yes content:"\\b`+word+`\\b"`)
		if err != nil {
			return err
		}
		w.miss = 1
		fmt.Fprintf(w, "no use in the syntax trees; %d lines with this word [text]%s\n", len(hits), x.Note(ctx))
		for _, h := range hits[:min(n, len(hits))] {
			fmt.Fprintf(w, "%s:%d %s\n", h.Path, h.Line, short(h.Text))
		}
		more(w, n, len(hits))
		return nil
	}
	exact, files := 0, map[string]bool{}
	for _, u := range uses {
		files[u.File] = true
		if u.Exact {
			exact++
		}
	}
	w.exact = min(exact, 1)
	label := "[syntax]"
	if exact == len(uses) {
		label = "[exact]"
	} else if exact > 0 {
		label = fmt.Sprintf("[%d exact, others syntax: marked ~]", exact)
	}
	fmt.Fprintf(w, "%d uses in %d files %s\n", len(uses), len(files), label)
	if exact < len(uses) {
		base := name[strings.LastIndexAny(name, ".:")+1:]
		if len(targets) > 0 {
			base = targets[0].Name
		}
		same, err := x.defs(ctx, "WHERE d.name=? AND d.kind<>'file'", base)
		if err != nil {
			return err
		}
		if len(same) > 1 {
			fmt.Fprintf(w, "! %d definitions have the name %s; the type is not checked. Exact: shrews scip\n", len(same), base)
		}
	}
	last, in := "", ""
	var src []string
	for _, u := range uses[:min(n, len(uses))] {
		if u.File != last {
			fmt.Fprintln(w, u.File)
			last, in, src = u.File, "\x00", x.lines(u.File)
		}
		if u.In != in {
			in = u.In
			if in == "" {
				fmt.Fprintln(w, "  (file scope)")
			} else {
				fmt.Fprintf(w, "  in %s\n", in)
			}
		}
		mark := ""
		if exact > 0 && !u.Exact {
			mark = "~"
		}
		fmt.Fprintf(w, "    %s%d %s\n", mark, u.Line, short(strings.TrimSpace(cut(src, u.Line, u.Line))))
	}
	more(w, n, len(uses))
	return nil
}

func (x *Index) calls(ctx context.Context, w *meter, name string, n int) error {
	ds, err := x.Lookup(ctx, name)
	if err != nil {
		return err
	}
	if summarizeName(w, name, ds, n) {
		return nil
	}
	n = cmp.Or(max(n, 0), 40)
	ds = slices.DeleteFunc(ds, func(d Def) bool { return d.Kind == "file" })
	if len(ds) == 0 {
		return x.missing(ctx, w, name)
	}
	for i, d := range ds {
		if i == 3 {
			fmt.Fprintf(w, "%d more definitions; use Type.%s or file:%s\n", len(ds)-i, d.Name, d.Name)
			break
		}
		g, err := x.near(ctx, []Def{d}, nil)
		if err != nil {
			return err
		}
		fmt.Fprintf(w, "%s %s\n", d.loc(), d.Sig)
		for _, s := range []struct {
			title  string
			es     []edge
			to     bool
			unsure int
			hint   string
		}{{"calls", g.out[d.ID], true, g.unsure[d.ID], ""}, {"called by", g.in[d.ID], false, g.maybe[d.Name], "; see refs " + d.Name}} {
			fmt.Fprintf(w, "%s %d\n", s.title, len(s.es))
			shown := s.es[:min(n, len(s.es))]
			other := func(e edge) int64 {
				if s.to {
					return e.to
				}
				return e.from
			}
			list, by := []int64{}, map[int64]*Def{}
			for _, e := range shown {
				list = append(list, other(e))
			}
			ds, err := x.defs(ctx, "WHERE d.id"+inList, jsonList(list))
			if err != nil {
				return err
			}
			for i := range ds {
				by[ds[i].ID] = &ds[i]
			}
			for _, e := range shown {
				o := by[other(e)]
				if o == nil {
					continue // it changed a moment ago
				}
				fmt.Fprintf(w, "  %s:%d %s [%s]\n", o.File, o.Line, o.full(), e.label())
			}
			more(w, n, len(s.es))
			if s.unsure > 0 {
				fmt.Fprintf(w, "  + %d calls to a name with several definitions, not resolved%s\n", s.unsure, s.hint)
			}
		}
	}
	return nil
}
