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
	"math"
	"os"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Usage describes the questions. The CLI, the MCP server and `shrews agents` all show this text.
const Usage = `s QUERY           text or regex search. Filters: file:PATH -file:PATH lang:go case:yes "exact phrase"
find WORDS        find functions, types and documents by meaning words (BM25)
show NAME|FILE    source of a definition (Name, Type.Name, file.go:Name, file.go:42); a file path gives its outline
refs NAME         who uses NAME, grouped by file, with the function that holds each use
calls NAME        what NAME calls, and who calls NAME
show NAME -in BRANCH   the same question on another branch; also for s, find and refs
merge [BRANCH]    what a merge of BRANCH (default: the base branch) breaks: conflicts, changes on both sides, changed functions in use`

// Labels explains how much to trust an answer.
const Labels = `Labels: [exact] = compiler data (SCIP). [syntax] = same name in the syntax tree, can be a different symbol. [text] = text match only.`

const defCols = "d.id, d.name, d.parent, d.kind, d.sig, f.path, f.lang, d.doc, d.line, d.end FROM def d JOIN file f ON f.id=d.file "

func (x *Index) defs(ctx context.Context, where string, a ...any) ([]Def, error) {
	if x.skip != "" { // before a LIMIT
		where, a = "AND f.path NOT"+inList+" "+where, append([]any{x.skip}, a...)
	}
	return queryDefs(ctx, x.db, where, a...)
}

func queryDefs(ctx context.Context, q querier, where string, a ...any) ([]Def, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+defCols+where, a...)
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

// Lookup finds definitions by Name, Parent.Name, path:Name or path:line.
func (x *Index) Lookup(ctx context.Context, s string) ([]Def, error) {
	return both(x, func(x *Index) ([]Def, error) { return x.lookup(ctx, s) }, defFile)
}

func (x *Index) lookup(ctx context.Context, s string) ([]Def, error) {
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
		ORDER BY d.kind='file', d.kind='variable', f.path LIKE '%test%', d.line=d.end, length(f.path), f.path, d.line LIMIT 200`,
		base, parent, parent, "%."+parent, file, "%"+file+"%")
}

func cutLast(s, sep string) (string, string, bool) {
	if i := strings.LastIndex(s, sep); i > 0 && i < len(s)-1 {
		return s[:i], s[i+1:], true
	}
	return s, "", false
}

// Run answers one question, such as ["show", "Open"]. Args can hold -n LIMIT.
func (x *Index) Run(ctx context.Context, w io.Writer, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("no command. Use:\n%s", Usage)
	}
	m, start := &meter{Writer: w}, time.Now()
	err := x.run(ctx, m, args)
	cmd := args[0]
	if cmd == "search" {
		cmd = "s"
	}
	x.record(cmd, event{Tokens: m.n / 4, Miss: m.miss, Cut: m.cut, Exact: m.exact}, start, err)
	return err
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
		if args[0] == "calls" {
			return errors.New("`calls` has no option -in; use refs NAME -in BRANCH")
		}
		s, err := x.side(ctx, *in, math.MaxInt)
		if err != nil {
			return err
		}
		defer s.Close()
		x = s
	}
	limit := func(d int) int {
		if *n > 0 {
			return *n
		}
		return d
	}
	switch args[0] {
	case "s", "search":
		return x.search(ctx, w, strings.Join(pos, " "), limit(30))
	case "find":
		return x.find(ctx, w, strings.Join(pos, " "), limit(8))
	}
	for i, p := range pos {
		if i > 0 {
			fmt.Fprintln(w)
		}
		var err error
		switch args[0] {
		case "show":
			err = x.show(ctx, w, p, limit(3))
		case "refs":
			err = x.refs(ctx, w, p, limit(60))
		case "calls":
			err = x.calls(ctx, w, p, limit(40))
		default:
			return fmt.Errorf("unknown command %q. Use:\n%s", args[0], Usage)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func more(w *meter, shown, total int) {
	if total > shown {
		w.cut = 1
		fmt.Fprintf(w, "(%d of %d shown; use -n %d for more)\n", shown, total, min(total, shown*4))
	}
}

func (x *Index) search(ctx context.Context, w *meter, q string, n int) error {
	hits, partial, err := x.Text(ctx, q)
	if e := (*syntax.Error)(nil); errors.As(err, &e) {
		return fmt.Errorf("%w. To find special characters, write \\( for ( and \\[ for [", err)
	}
	if err != nil {
		return err
	}
	if partial {
		defer fmt.Fprintf(w, "stopped after %s: the answer is not complete. Use a longer word, or file: and lang:\n", textLimit)
	}
	if len(hits) == 0 {
		w.miss = 1
		fmt.Fprintln(w, "no match [text]"+x.Note(ctx))
		return nil
	}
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
func (x *Index) Find(ctx context.Context, q string, n int) ([]Def, error) {
	own := 0
	ds, err := both(x, func(i *Index) ([]Def, error) {
		ds, err := i.findIn(ctx, q, n)
		if i.skip == "" {
			own = len(ds)
		}
		return ds, err
	}, defFile)
	if x.here == nil || err != nil {
		return ds, err
	}
	var out []Def // the scores of two indexes do not compare, so take one of each in turn
	for i := range max(own, len(ds)-own) {
		if i < own {
			out = append(out, ds[i])
		}
		if own+i < len(ds) {
			out = append(out, ds[own+i])
		}
	}
	return out[:min(n, len(out))], nil
}

func (x *Index) findIn(ctx context.Context, q string, n int) ([]Def, error) {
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
	db, _, _ := x.words(ctx)
	for i := 0; db == nil && i < 20; i++ { // another process can be between its two commits
		if fs, err := x.files(ctx, "LIMIT 1"); err != nil || len(fs) == 0 {
			return nil, err
		}
		time.Sleep(50 * time.Millisecond)
		db, _, _ = x.words(ctx)
	}
	if db == nil {
		return nil, errors.New("the words of `find` are missing; run `shrews index`")
	}
	defer db.Close()
	for limit := n*5 + 20; ; limit *= 8 {
		best := [][2]float64{} // id and score
		if err := each(ctx, db, func(rows *sql.Rows) error {
			best = append(best, [2]float64{})
			return rows.Scan(&best[len(best)-1][0], &best[len(best)-1][1])
		}, "SELECT rowid, bm25(ft,5,2,1) AS s FROM ft WHERE ft MATCH ? ORDER BY s LIMIT ?", strings.Join(terms, " OR "), limit); err != nil {
			return nil, err
		}
		b, err := json.Marshal(best)
		if err != nil {
			return nil, err
		}
		ds, err := x.defs(ctx, `JOIN json_each(?) r ON d.id=r.value->>0
			ORDER BY r.value->>1 * CASE WHEN f.path LIKE '%test%' THEN ? ELSE 1 END, r.key LIMIT ?`, string(b), weight, n)
		if err != nil || x.skip == "" || len(ds) >= n || len(best) < limit {
			return ds, err
		} // else the best ones are in files that are different on the other branch
	}
}

func (x *Index) lines(file string) []string {
	if x.here != nil && !x.hidden[file] {
		x = x.here
	}
	b, err := os.ReadFile(x.path(file))
	if err != nil {
		return nil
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
	return both(x, func(x *Index) ([]Def, error) {
		return x.defs(ctx, "WHERE f.path=? ORDER BY d.line, d.end DESC", file)
	}, defFile)
}

// showFile answers for the last part of a path. It returns false if no file has it.
func (x *Index) showFile(ctx context.Context, w *meter, name string) (bool, error) {
	hidden := len(x.hidden)
	fs, err := both(x, func(x *Index) ([]fileInfo, error) {
		return x.files(ctx, "WHERE substr(path, -length(?1)) = ?1 ORDER BY path LIMIT ?2", "/"+strings.TrimPrefix(name, "/"), 11+hidden)
	}, func(f fileInfo) string { return f.path })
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
func (x *Index) Uses(ctx context.Context, name string) (uses []Use, targets []Def, err error) {
	if x.here == nil {
		return x.usesOf(ctx, name)
	}
	if targets, err = x.Lookup(ctx, name); err != nil {
		return nil, nil, err
	}
	if _, last, ok := cutLast(name, ":"); ok && len(targets) > 0 && strings.Trim(last, "0123456789") == "" {
		name = targets[0].full() // a line means a different thing in each index
	}
	uses, err = both(x, func(x *Index) ([]Use, error) {
		us, _, err := x.usesOf(ctx, name)
		return us, err
	}, func(u Use) string { return u.File })
	slices.SortStableFunc(uses, func(a, b Use) int { return strings.Compare(a.File, b.File) })
	return uses, targets, err
}

func (x *Index) usesOf(ctx context.Context, name string) (uses []Use, targets []Def, err error) {
	if targets, err = x.Lookup(ctx, name); err != nil {
		return nil, nil, err
	}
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
	rows, err := x.db.QueryContext(ctx, `SELECT o.sym, o.file, f.path, o.line, o.def, coalesce(d.name,''), coalesce(d.parent,'') FROM sym s
		JOIN occ o ON o.sym=s.id JOIN file f ON f.id=o.file LEFT JOIN def d ON d.id=o.def WHERE s.name=?`, base)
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
	rows, err = x.db.QueryContext(ctx, `SELECT f.id, f.scip, f.path, r.value->>2, coalesce(d.id,0), coalesce(d.name,''), coalesce(d.parent,'') FROM json_each(?) r
		JOIN file f ON f.id=r.value->>0 LEFT JOIN def d ON r.value->>1>0 AND d.id=f.def+r.value->>1-1`, string(b))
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
	uses, targets, err := x.Uses(ctx, name)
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
		same, err := both(x, func(x *Index) ([]Def, error) { return x.defs(ctx, "WHERE d.name=? AND d.kind<>'file'", base) }, defFile)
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
