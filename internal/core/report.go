package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
)

const (
	logName = "log.jsonl"
	maxLog  = 1 << 20 // then the log moves to log.jsonl.old, so at most two files exist
)

// event is one line of the local log. All fields are numbers, so no name, path, question or answer can get into it.
type event struct {
	Version int64 `json:"v"`   // 1.2.3 = 1002003, 0 = not a release
	Cmd     int   `json:"cmd"` // place in logCmds
	MS      int64 `json:"ms"`
	List    int64 `json:"list,omitempty"`  // ms to find the changed files
	Parse   int64 `json:"parse,omitempty"` // ms to parse and store them
	Save    int64 `json:"save,omitempty"`  // ms to build the database indexes and commit
	Text    int64 `json:"text,omitempty"`  // ms to build the text index
	Mem     int64 `json:"mem,omitempty"`   // MB, the peak of the process
	Files   int   `json:"files,omitempty"`
	Changed int   `json:"changed,omitempty"`
	Failed  int   `json:"failed,omitempty"`  // files that do not parse
	Skipped int   `json:"skipped,omitempty"` // too large, or not usable from a SCIP file
	Tokens  int   `json:"tokens,omitempty"`  // of the answer, estimated
	Miss    int   `json:"miss,omitempty"`    // 1 = nothing found
	Cut     int   `json:"cut,omitempty"`     // 1 = more results than shown
	Exact   int   `json:"exact,omitempty"`   // 1 = the answer has SCIP data
	Err     int   `json:"err,omitempty"`
}

// logCmds gives each command its number. Add new ones at the end only.
var logCmds = strings.Fields("other index update scip graph s find show refs calls")

// version is 1002003 for v1.2.3 and 0 for a build that is not a release.
func (x *Index) version() int64 {
	var major, minor, patch int64
	if n, _ := fmt.Sscanf(x.Version, "v%d.%d.%d", &major, &minor, &patch); n < 3 {
		return 0
	}
	return major*1e6 + minor*1e3 + patch
}

func versionName(v int64) string { return fmt.Sprintf("%d.%d.%d", v/1e6, v/1e3%1e3, v%1e3) }

// record adds one line to the log. A log that cannot be written must not stop an answer.
func (x *Index) record(cmd string, e event, start time.Time, err error) {
	if os.Getenv("SHREWS_LOG") == "off" {
		return
	}
	e.Version = x.version()
	e.Cmd, e.MS = max(0, slices.Index(logCmds, cmd)), time.Since(start).Milliseconds()
	e.Mem = peakMemory() >> 20
	if err != nil {
		e.Err = 1
	}
	p := filepath.Join(x.Root, dirName, logName)
	if st, err := os.Stat(p); err == nil && st.Size() > maxLog {
		_ = os.Rename(p, p+".old")
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	b, _ := json.Marshal(e)
	_, _ = f.Write(append(b, '\n'))
}

// DeleteLog removes all that the log holds.
func (x *Index) DeleteLog() error {
	p := filepath.Join(x.Root, dirName, logName)
	for _, f := range []string{p, p + ".old"} {
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// count hides the number itself: 123456 -> 10^5.
func count(n int) string {
	if n < 10 {
		return "<10"
	}
	return fmt.Sprintf("10^%d", len(strconv.Itoa(n))-1)
}

// about keeps one digit that is not zero: 0 = not known.
func about(n float64, unit string) string {
	if n <= 0 {
		return "-"
	}
	p := math.Pow(10, math.Floor(math.Log10(n)))
	return fmt.Sprintf("~%.0f%s", max(1, math.Round(n/p)*p), unit)
}

func aboutMS(ms int64) string {
	if ms >= 1000 {
		return about(float64(ms)/1000, " s")
	}
	return about(float64(ms), " ms")
}

// aboutTime is aboutMS for a time that is known, so 0 is fast.
func aboutTime(ms int64) string {
	if ms == 0 {
		return "<1 ms"
	}
	return aboutMS(ms)
}

func aboutBytes(n int64) string {
	if n >= 1e9 {
		return about(float64(n)/1e9, " GB")
	}
	return about(float64(n)/1e6, " MB")
}

// tenths rounds a share to 10%.
func tenths(part, all int) string {
	return fmt.Sprintf("%.0f%%", 10*math.Round(10*float64(part)/float64(max(1, all))))
}

// percentile is the nearest rank.
func percentile[T cmp.Ordered](v []T, pct int) T {
	v = slices.Sorted(slices.Values(v))
	return v[(pct*len(v)+99)/100-1]
}

// Report writes a summary of the index and the log. The numbers of the repository are rounded and there are no names, so it is safe to share.
func (x *Index) Report(ctx context.Context, w io.Writer) error {
	p := filepath.Join(x.Root, dirName, logName)
	groups := map[[2]int64][]event{}
	var first event // the largest index run
	for _, f := range []string{p + ".old", p} {
		b, err := os.ReadFile(f)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		for l := range bytes.Lines(b) {
			var e event
			if json.Unmarshal(l, &e) == nil && e.Cmd >= 0 && e.Cmd < len(logCmds) {
				k := [2]int64{e.Version, int64(e.Cmd)}
				groups[k] = append(groups[k], e)
				if e.Changed > first.Changed {
					first = e
				}
			}
		}
	}
	var files, defs, refs, names int // max: to count all rows takes too long on a large index
	if err := x.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM file),(SELECT count(*) FROM def),
		(SELECT coalesce(max(rowid),0) FROM ref),(SELECT coalesce(max(id),0) FROM name)`).Scan(&files, &defs, &refs, &names); err != nil {
		return err
	}
	var langs []string
	rows, err := x.db.QueryContext(ctx, "SELECT CASE lang WHEN '' THEN 'other' ELSE lang END, count(*) FROM file GROUP BY 1 ORDER BY 2 DESC")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var l string // from extLang, so it is never a name from the repository
		var n int
		if err := rows.Scan(&l, &n); err != nil {
			return err
		}
		langs = append(langs, l+" "+count(n))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	size, text := x.sizes()
	scip := "no"
	if x.Exact(ctx) {
		scip = "yes"
	}
	fmt.Fprintf(w, `shrews report v%s. Rounded numbers, no names, no paths. Nothing was sent; copy this text to share it.

machine       %s/%s, %d cores, %d GB
repository    %s files, %s definitions, %s references, %s names
languages     %s
index         database %s, text %s, SCIP %s
largest index list %s, parse %s, save %s, text %s, memory %s

History from the local log. "version" is the version that ran the command.

`, versionName(x.version()), runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), totalMemory()>>30, count(files), count(defs), count(refs), count(names), strings.Join(langs, ", "),
		aboutBytes(size-text), aboutBytes(text), scip, aboutMS(first.List), aboutMS(first.Parse), aboutMS(first.Save), aboutMS(first.Text), aboutBytes(first.Mem<<20))
	t := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(t, "version\tcommand\truns\tp50\tp95\tcheck p95\tmemory\tfailed\tskipped\ttokens p50\ttokens p95\tnothing found\tcut\texact\terror\t")
	for _, k := range slices.SortedFunc(maps.Keys(groups), func(a, b [2]int64) int { return slices.Compare(a[:], b[:]) }) {
		es := groups[k]
		at := func(pct int, get func(event) int64) int64 {
			v := make([]int64, len(es))
			for i, e := range es {
				v[i] = get(e)
			}
			return percentile(v, pct)
		}
		share := func(get func(event) int) string {
			n := 0
			for _, e := range es {
				n += get(e)
			}
			return tenths(n, len(es))
		}
		ms := func(e event) int64 { return e.MS }
		tokens := func(e event) int64 { return int64(e.Tokens) }
		fmt.Fprintf(t, "%s\t%s\t", versionName(k[0]), logCmds[k[1]])
		for _, s := range []string{
			count(len(es)), aboutTime(at(50, ms)), aboutTime(at(95, ms)),
			aboutMS(at(95, func(e event) int64 { return e.List })), aboutBytes(at(100, func(e event) int64 { return e.Mem << 20 })),
			count(int(at(100, func(e event) int64 { return int64(e.Failed) }))), count(int(at(100, func(e event) int64 { return int64(e.Skipped) }))),
			about(float64(at(50, tokens)), ""), about(float64(at(95, tokens)), ""),
			share(func(e event) int { return e.Miss }), share(func(e event) int { return e.Cut }),
			share(func(e event) int { return e.Exact }), share(func(e event) int { return e.Err }),
		} {
			fmt.Fprint(t, s, "\t")
		}
		fmt.Fprintln(t)
	}
	return t.Flush()
}

// meter counts the size of an answer and keeps what the log needs to know about it.
type meter struct {
	io.Writer
	n                int
	miss, cut, exact int
}

func (m *meter) Write(b []byte) (int, error) {
	m.n += len(b)
	return m.Writer.Write(b)
}
