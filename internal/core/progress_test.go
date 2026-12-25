package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// watch collects the output of x. live = true is a terminal.
func watch(x *Index, live bool) (logs, lines func() []string) {
	var mu sync.Mutex
	var a, b []string
	x.Log = func(f string, v ...any) { mu.Lock(); defer mu.Unlock(); a = append(a, fmt.Sprintf(f, v...)) }
	if live {
		x.Live = func(s State) {
			mu.Lock()
			defer mu.Unlock()
			if s.N == 0 {
				b = append(b, "")
			} else {
				b = append(b, s.String())
			}
		}
	}
	get := func(p *[]string) func() []string {
		return func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(*p) }
	}
	return get(&a), get(&b)
}

func empty(t *testing.T) *Index {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, dirName), 0o755); err != nil {
		t.Fatal(err)
	}
	return &Index{Root: root}
}

func equal(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestProgressLog(t *testing.T) {
	x := empty(t)
	logs, _ := watch(x, false)
	synctest.Test(t, func(t *testing.T) {
		p := x.startProgress(false)
		p.begin(phaseParse, 1000)
		for range 25 { // 20 files/s
			time.Sleep(500 * time.Millisecond) // never at the same moment as the reporter
			p.done.Add(20)
			time.Sleep(500 * time.Millisecond)
		}
		time.Sleep(38 * time.Second) // it hangs: the recent rate goes down, then there is no ETA
		p.begin(phaseSave, 0)
		time.Sleep(12 * time.Second)
		p.stop(nil)
	})
	equal(t, logs(),
		"[2/5] parse: started",
		"[2/5] parse: 200/1000 files (20%), 20 files/s, 10s, ETA 40s",
		"[2/5] parse: 400/1000 files (40%), 20 files/s, 20s, ETA 30s",
		"[2/5] parse: 500/1000 files (50%), 17 files/s, 30s, ETA 29s",
		"[2/5] parse: 500/1000 files (50%), 10 files/s, 40s, ETA 50s",
		"[2/5] parse: 500/1000 files (50%), 3 files/s, 50s, ETA 2m30s",
		"[2/5] parse: 500/1000 files (50%), 0 files/s, 1m00s",
		"[2/5] parse: done in 1m03s",
		"[3/5] save: started",
		"[3/5] save: 10s",
		"[3/5] save: done in 12s",
	)
	if fileExists(x.progressFile()) {
		t.Error("the progress file stays after the end")
	}
}

func TestProgressTerminal(t *testing.T) {
	x := empty(t)
	logs, lines := watch(x, true)
	synctest.Test(t, func(t *testing.T) {
		p := x.startProgress(false)
		p.begin(phaseText, 0) // no files: no percent and no division by zero
		time.Sleep(1100 * time.Millisecond)
		p.begin(phaseText, 7)
		p.done.Add(7)
		time.Sleep(6 * time.Second)
		p.stop(errors.New("stopped"))
	})
	equal(t, logs(), "[4/5] text: started", "[4/5] text: done in 1s", "[4/5] text: started")
	got := lines()
	if n := len(got); n < 30 || n > 7*5+3 { // and one for each start and for the end
		t.Errorf("%d updates in 7 s", n)
	}
	if got[0] != "[4/5] text: 0s" || got[len(got)-1] != "" {
		t.Errorf("first %q, last %q", got[0], got[len(got)-1])
	}
	if s := got[len(got)-2]; !strings.HasPrefix(s, "[4/5] text: 7/7 files (100%)") || strings.Contains(s, "ETA") {
		t.Errorf("complete: %q", s)
	}
}

func TestClock(t *testing.T) {
	for d, want := range map[time.Duration]string{0: "0s", 59900 * time.Millisecond: "59s", 724 * time.Second: "12m04s", 3723 * time.Second: "1h02m03s"} {
		if got := clock(d); got != want {
			t.Errorf("%v: %s, want %s", d, got, want)
		}
	}
}

func TestPhases(t *testing.T) {
	x := setup(t)
	logs, _ := watch(x, false)
	update(t, x, false)
	write(t, x.Root, "new.go", "package a\n")
	update(t, x, false) // a small update before an answer says nothing
	equal(t, logs())
	update(t, x, true)
	update(t, x, true)
	got := regexp.MustCompile(` in \d+s`).ReplaceAllString(strings.Join(logs(), "\n"), "")
	equal(t, strings.Split(got, "\n"),
		"[1/5] list: started", "[1/5] list: done", "[4/5] text: started", "[4/5] text: done", "[5/5] text save: started", "[5/5] text save: done",
		"[1/5] list: started", "[1/5] list: done")
}

// Files that do not parse, are binary, or are gone also count.
func TestCountReachesTotal(t *testing.T) {
	x := setup(t)
	ctx := context.Background()
	write(t, x.Root, "deep.go", "package a\n\nvar x = "+strings.Repeat("(", 20000)+"1"+strings.Repeat(")", 20000)+"\n")
	write(t, x.Root, "new.bin", "a\x00b")
	l, err := x.list(ctx)
	if err != nil {
		t.Fatal(err)
	}
	l.files["gone.go"] = fileInfo{path: "gone.go"}
	p := x.startProgress(false)
	defer p.stop(nil)
	counts := map[string]int64{}
	x.Log = func(f string, a ...any) {
		if strings.Contains(f, "done in") {
			counts[a[0].(string)] = p.done.Load()
		}
	}
	failed, err := x.apply(ctx, p, nil, l.files, nil)
	if err != nil || failed != 1 {
		t.Errorf("%d failed, want 1; %v", failed, err)
	}
	if err := os.Remove(x.path("main.go")); err != nil { // the text phase cannot read it
		t.Fatal(err)
	}
	if err := x.buildText(ctx, p, nil); err != nil {
		t.Fatal(err)
	}
	if n := int64(len(repo)); counts["[2/5] parse"] != n+3 || counts["[4/5] text"] != n+2 {
		t.Errorf("%v, want %d and %d", counts, n+3, n+2)
	}
}

func TestTooLarge(t *testing.T) {
	x := setup(t)
	write(t, x.Root, ConfigName, "max-size 0.1MB\n")
	write(t, x.Root, "z.txt", strings.Repeat("a\n", 1<<19))
	write(t, x.Root, "big.txt", strings.Repeat("a\n", 1<<18))
	files, limit, err := x.TooLarge(context.Background())
	if err != nil || MB(limit) != "0.1 MB" {
		t.Errorf("limit %s %v", MB(limit), err)
	}
	equal(t, files, "big.txt (0.5 MB)", "z.txt (1 MB)")
	if st := update(t, x, true); st.TooLarge != 2 || st.MaxSize != limit {
		t.Errorf("%+v", st)
	}
}

// The update still writes after a stop, so the lock must stay until it ends.
func TestLockOutlivesContext(t *testing.T) {
	x := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	unlock, err := x.lock(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	p := x.startProgress(true)
	p.begin(phaseTextSave, 0)
	cancel()
	time.Sleep(50 * time.Millisecond)
	has(t, x.Running(context.Background()), "index running", "[5/5] text save")
	p.stop(ctx.Err())
	unlock()
	if s := x.Running(context.Background()); s != "" {
		t.Errorf("after the end: %s", s)
	}
}

// The fast way must give the same values as lstat, or each file looks changed.
func TestStat(t *testing.T) {
	x := empty(t)
	for _, n := range []string{"a.txt", "é ü.go", "sub/b.txt", "sub/._b.txt", "sub/c.txt"} {
		write(t, x.Root, n, n)
	}
	for i := range 3000 { // more than one buffer
		write(t, x.Root, fmt.Sprintf("many/a_long_file_name_for_the_buffer_%d.txt", i), strings.Repeat("x", i%7))
	}
	if err := os.Symlink("a.txt", x.path("link")); err != nil {
		t.Skip(err)
	}
	var files []string
	for _, d := range []string{".", "sub", "many"} {
		es, err := os.ReadDir(x.path(d))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range es {
			files = append(files, filepath.ToSlash(filepath.Join(d, e.Name())))
		}
	}
	got := make([]stat, len(files))
	x.stat(append(files, "gone"), func(i int, st stat) { got[i] = st })
	for i, f := range files {
		in, err := os.Lstat(x.path(f))
		if err != nil {
			t.Fatal(err)
		}
		if g := got[i]; g.mtime != in.ModTime().UnixNano() || g.mode.IsDir() != in.IsDir() || g.mode.IsRegular() != in.Mode().IsRegular() || g.mode.IsRegular() && g.size != in.Size() {
			t.Errorf("%s: %+v, want %v", f, g, in)
		}
	}
	if (&lister{}).wants("sub/._b.txt") {
		t.Error("the index wants a ._ file")
	}
}
