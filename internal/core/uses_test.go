package core

import (
	"context"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestWordsOf(t *testing.T) {
	re := regexp.MustCompile(`\p{Lu}+[\p{Ll}\d]*|[\p{Ll}\d]+|\p{Lo}+`) // the rule in one line; the loop is faster
	letters := []rune("aZbQ09_ .-éÉßÀ中文日ªǅʰ٣\u0301\ufffd")
	for range 50000 {
		var b []byte
		for range rand.Intn(14) {
			if rand.Intn(12) == 0 {
				b = append(b, byte(128+rand.Intn(128)))
			} else {
				b = append(b, string(letters[rand.Intn(len(letters))])...)
			}
		}
		if s := string(b); !slices.Equal(re.FindAllString(s, -1), slices.Collect(wordsOf(s))) {
			t.Fatalf("%q: %q", s, slices.Collect(wordsOf(s)))
		}
	}
	if s := split("parseHTTPRequest2"); s != "parse http request2 " {
		t.Error(s)
	}
}

func TestSegments(t *testing.T) {
	names := []string{"a", "b\x00c", "\xff\xfe", "é", "Close", "Open"}
	var us []use
	add := func(name string, file int64) {
		lines := []int{rand.Intn(3) + 1}
		for range rand.Intn(5) {
			lines = append(lines, lines[len(lines)-1]+1+rand.Intn(100000))
		}
		us = append(us, use{name: name, file: file, def: rand.Intn(1000), call: rand.Intn(2) == 0, at: packLines(lines)})
		if u := us[len(us)-1]; !slices.Equal(u.lines(), lines) || u.n() != len(lines) {
			t.Fatalf("%v: %v, %d", lines, u.lines(), u.n())
		}
	}
	for i := range 20000 {
		add(names[i%len(names)], int64(rand.Intn(1<<40))) // one name is larger than a block, and the files are not in order
		add(fmt.Sprintf("name%d", rand.Intn(5000)), int64(i))
	}
	var got []use
	s := encode(slices.Clone(us))
	for i, b := range s.blocks {
		if i > 0 && s.blocks[i-1].first >= b.first {
			t.Errorf("%q comes after %q", b.first, s.blocks[i-1].first)
		}
		decode(b.data, "", func(u use) { got = append(got, u) })
	}
	key := func(a, b use) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) }
	slices.SortFunc(us, key)
	slices.SortFunc(got, key)
	if s.n != len(us) || !reflect.DeepEqual(us, got) {
		t.Errorf("%d uses, want %d", len(got), len(us))
	}
	if e := encode(nil); e.n != 0 || e.blocks != nil {
		t.Errorf("%+v", e)
	}
}

func count1(t *testing.T, x *Index, q string) (n int) {
	t.Helper()
	if err := x.db.QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Each change makes a segment. After many, one segment has only the uses of the current files.
func TestJoin(t *testing.T) {
	x := setup(t)
	for i := range maxSmall + 5 {
		write(t, x.Root, "e.go", fmt.Sprintf("package e\n\nfunc user%d() { check(%d) }\n", i, i))
		update(t, x, false)
		if i%25 == 0 {
			has(t, ask(t, x, "refs", "check"), "2 uses in 2 files", fmt.Sprintf("in user%d", i))
		}
	}
	if n := count1(t, x, "SELECT count(*) FROM seg"); n > 10 {
		t.Errorf("%d segments", n)
	}
	if err := os.Remove(filepath.Join(x.Root, "e.go")); err != nil {
		t.Fatal(err)
	}
	update(t, x, false)
	has(t, ask(t, x, "refs", "check"), "1 uses in 1 files")
	has(t, ask(t, x, "refs", "Open"), "2 uses in 2 files") // from before all changes

	// Most uses are old: large segments are written again too.
	if _, err := x.db.Exec("UPDATE seg SET n=n+?", 3*segmentUses); err != nil {
		t.Fatal(err)
	}
	write(t, x.Root, "f.go", "package e\n\nfunc last() { check(1) }\n")
	update(t, x, false)
	if n, m := count1(t, x, "SELECT sum(n) FROM seg"), count1(t, x, "SELECT sum(uses) FROM file"); n != m {
		t.Errorf("%d uses in the segments, %d in the files", n, m)
	}
	has(t, ask(t, x, "refs", "check"), "2 uses in 2 files", "in last")
}

// A crash between the two databases, or a lost file: the words come back, and the SCIP data stays.
func TestLostWords(t *testing.T) {
	x := exactRepo(t)
	file := func() string {
		db, f, _ := x.words(t.Context())
		if db == nil {
			t.Fatal("no words")
		}
		_ = db.Close()
		return filepath.Join(x.Root, dirName, f)
	}
	for name, lose := range map[string]func() error{
		"deleted": func() error { return os.Remove(file()) },
		"crash": func() error {
			db, err := openDB(file())
			if err != nil {
				return err
			}
			defer db.Close()
			_, err = db.Exec("PRAGMA user_version=77")
			return err
		},
	} {
		old := file()
		if err := lose(); err != nil {
			t.Fatal(err)
		}
		if _, err := x.Find(t.Context(), "coffee", 5); err == nil {
			t.Errorf("%s: lost words give no error", name)
		}
		write(t, x.Root, "late.md", "# Late\n\nA teapot, "+name+".\n")
		update(t, x, false)
		has(t, ask(t, x, "find", "coffee"), "README.md")
		has(t, ask(t, x, "find", "teapot "+name), "late.md")
		has(t, ask(t, x, "refs", "T.Close"), "[exact]")
		if now := file(); now == old || len(listDir(filepath.Join(x.Root, dirName), "words-*.db")) != 1 {
			t.Errorf("%s: %s, then %s", name, old, now)
		}
		if st := update(t, x, false); st.Updated != 0 {
			t.Errorf("%s: %+v", name, st)
		}
	}
	write(t, x.Root, "late.md", "# Late\n\nnothing\n")
	update(t, x, false)
	has(t, ask(t, x, "find", "teapot"), "no match")
}

// The tables of format 1, as v0.4.2 made them.
const schema1 = `CREATE TABLE meta(k TEXT PRIMARY KEY, v TEXT);
CREATE TABLE file(id INTEGER PRIMARY KEY, path TEXT UNIQUE, lang TEXT, size INT, mtime INT, hash INT, zok INT DEFAULT 0, scip INT DEFAULT 0, err TEXT DEFAULT '');
CREATE TABLE name(id INTEGER PRIMARY KEY, text TEXT UNIQUE);
CREATE TABLE def(id INTEGER PRIMARY KEY AUTOINCREMENT, file INT, name TEXT, parent TEXT, kind TEXT, doc INT, line INT, end INT, sig TEXT);
CREATE TABLE ref(name INT, file INT, def INT, call INT, lines TEXT);
CREATE VIRTUAL TABLE ft USING fts5(name, path, body, content='', contentless_delete=1, tokenize='porter');
CREATE TABLE sym(id INTEGER PRIMARY KEY, symbol TEXT UNIQUE, name TEXT, parent TEXT, path TEXT DEFAULT '', line INT DEFAULT 0, stale INT DEFAULT 0);
CREATE TABLE occ(sym INT, file INT, def INT, line INT);
CREATE INDEX def_name ON def(name);
INSERT INTO meta VALUES('gen','7'),('zoekt','zoekt-1'),('scope','{"Include":["store"]}');
INSERT INTO file(path,zok) VALUES('gone.go',1);
INSERT INTO occ VALUES(1,1,1,1);
PRAGMA user_version=1;`

func TestFormat1(t *testing.T) {
	root := t.TempDir()
	for n, s := range repo {
		write(t, root, n, s)
	}
	write(t, root, dirName+"/config.yaml", "exclude: [\"*.md\"]\n")
	db, err := openDB(filepath.Join(root, dirName, "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schema1); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	x, err := Open(root) // a command without an update, such as report
	if err != nil {
		t.Fatal(err)
	}
	if err := x.Close(); err != nil {
		t.Fatal(err)
	}
	if x, err = Open(root); err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	var log []string
	x.Log = func(f string, a ...any) { log = append(log, fmt.Sprintf(f, a...)) }
	if st := update(t, x, false); st.Files != 1 || st.Updated != 1 {
		t.Errorf("the scope of the user is gone: %+v", st)
	}
	update(t, x, false)
	if s := strings.Join(log, "\n"); strings.Count(s, "needs a new index") != 1 || !strings.Contains(s, "`shrews scip` again") {
		t.Error(s)
	}
	has(t, ask(t, x, "refs", "check"), "1 uses in 1 files")
	has(t, ask(t, x, "s", "check"), "store/store.go")
	if b, err := os.ReadFile(filepath.Join(root, dirName, "config.yaml")); err != nil || !strings.Contains(string(b), "*.md") {
		t.Errorf("settings: %s %v", b, err)
	}
}

// A file that fills the queue alone must not stop the index.
func TestLargerThanQueue(t *testing.T) {
	x := setup(t)
	write(t, x.Root, "huge.txt", "needle\n")
	l, err := x.list(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	f := l.files["huge.txt"]
	f.size = 3 * maxWaiting * waitUnit
	l.files["huge.txt"] = f
	p := x.startProgress(true)
	defer p.stop(nil)
	if _, err := x.apply(t.Context(), p, nil, change{todo: l.files}); err != nil {
		t.Fatal(err)
	}
	has(t, ask(t, x, "find", "needle"), "huge.txt")
}

// The map of a large repository is slow, so an old one stays until the user wants a new one.
func TestOldMap(t *testing.T) {
	x := setup(t)
	edges := func(old bool, want int) {
		t.Helper()
		g, err := x.Graph(t.Context(), "file", "", 1, 0)
		if err != nil || g.Old != old || len(g.Edges) != want {
			t.Errorf("old %v, %d edges; want %v, %d (%v)", g.Old, len(g.Edges), old, want, err)
		}
	}
	edges(false, 1)
	write(t, x.Root, "store/b.go", "package store\n\nfunc b() { check(\"\") }\n")
	update(t, x, false)
	edges(false, 2) // it was fast
	if _, err := x.db.Exec("UPDATE meta SET v=(SELECT v FROM meta WHERE k='gen')||' 5000' WHERE k='map'"); err != nil {
		t.Fatal(err)
	}
	edges(false, 2)
	write(t, x.Root, "store/c.go", "package store\n\nfunc c() { check(\"\") }\n")
	update(t, x, false)
	edges(true, 2)
	has(t, ask(t, x, "calls", "check"), "c.go") // answers never use the map
	if g, err := x.Graph(t.Context(), "symbol", "check", 1, 0); err != nil || g.Old || len(g.Nodes) != 4 {
		t.Errorf("%+v %v", g, err)
	}
	if err := x.Remap(t.Context()); err != nil {
		t.Fatal(err)
	}
	edges(false, 3)
}

func opened(t *testing.T) *Index {
	t.Helper()
	x, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = x.Close() })
	return x
}

func TestFindWithoutFiles(t *testing.T) {
	x := opened(t)
	write(t, x.Root, dirName+"/config.yaml", "exclude: [\"*\"]\n")
	update(t, x, true)
	has(t, ask(t, x, "find", "anything"), "no match")
}

// An update that stops leaves no file with words behind after the next one.
func TestStoppedFirstIndex(t *testing.T) {
	x := opened(t)
	write(t, x.Root, "a.go", "package a\n\nfunc Kettle() {}\n")
	l, err := x.list(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	p := x.startProgress(true)
	defer p.stop(nil)
	ctx, cancel := context.WithCancel(t.Context())
	w, err := x.changeWords(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	w.close()
	if _, err := x.apply(ctx, p, nil, change{todo: l.files}); err == nil {
		t.Error("a stopped update gives no error")
	}
	update(t, x, true)
	has(t, ask(t, x, "find", "kettle"), "a.go")
	if fs := listDir(filepath.Join(x.Root, dirName), "words-*.db"); len(fs) != 1 {
		t.Error(fs)
	}
}

// An edit that keeps the size and the time: the first question tells it, the next one is right.
func TestHiddenEdit(t *testing.T) {
	x := setup(t)
	p := x.path("store/store.go")
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	write(t, x.Root, "store/store.go", strings.Replace(repo["store/store.go"], "return check(p)", "return chock(p)", 1))
	if err := os.Chtimes(p, st.ModTime(), st.ModTime()); err != nil {
		t.Fatal(err)
	}
	update(t, x, false)
	if err := x.Run(t.Context(), io.Discard, []string{"calls", "store.go:Open"}); err == nil || !strings.Contains(err.Error(), "ask again") {
		t.Error(err)
	}
	update(t, x, false)
	has(t, ask(t, x, "calls", "store.go:Open"), "calls 0")
}
