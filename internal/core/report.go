package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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
	Text    int64 `json:"text,omitempty"`  // ms to build the text index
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

// record adds one line to the log. A log that cannot be written must not stop an answer.
func (x *Index) record(cmd string, e event, start time.Time, err error) {
	if os.Getenv("SHREWS_LOG") == "off" {
		return
	}
	var major, minor, patch int64
	if n, _ := fmt.Sscanf(x.Version, "v%d.%d.%d", &major, &minor, &patch); n == 3 {
		e.Version = major*1e6 + minor*1e3 + patch
	}
	e.Cmd, e.MS = max(0, slices.Index(logCmds, cmd)), time.Since(start).Milliseconds()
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

// Report writes a summary of the log: numbers only, so it is safe to share.
func (x *Index) Report(w io.Writer) error {
	p := filepath.Join(x.Root, dirName, logName)
	groups := map[[2]int64][]event{}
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
			}
		}
	}
	fmt.Fprintf(w, "shrews report: %s/%s, %d cores. Nothing was sent; copy this text to share it.\n\n", runtime.GOOS, runtime.GOARCH, runtime.NumCPU())
	t := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(t, "version\tcommand\truns\tms p50\tms p95\tlist p95\tparse p95\ttext p95\tfiles\tchanged\tfailed\tskipped\ttokens p50\ttokens p95\tmiss %\tcut %\texact %\terror %\t")
	keys := make([][2]int64, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b [2]int64) int { return slices.Compare(a[:], b[:]) })
	for _, k := range keys {
		es := groups[k]
		at := func(pct int, get func(event) int) int { // nearest-rank percentile
			v := make([]int, len(es))
			for i, e := range es {
				v[i] = get(e)
			}
			slices.Sort(v)
			return v[(pct*len(v)+99)/100-1]
		}
		share := func(get func(event) int) (n int) {
			for _, e := range es {
				n += 100 * get(e)
			}
			return n / len(es)
		}
		ms := func(e event) int { return int(e.MS) }
		tokens := func(e event) int { return e.Tokens }
		fmt.Fprintf(t, "%d.%d.%d\t%s\t", k[0]/1e6, k[0]/1e3%1e3, k[0]%1e3, logCmds[k[1]])
		for _, n := range []int{
			len(es), at(50, ms), at(95, ms),
			at(95, func(e event) int { return int(e.List) }), at(95, func(e event) int { return int(e.Parse) }), at(95, func(e event) int { return int(e.Text) }),
			at(100, func(e event) int { return e.Files }), at(100, func(e event) int { return e.Changed }),
			at(100, func(e event) int { return e.Failed }), at(100, func(e event) int { return e.Skipped }),
			at(50, tokens), at(95, tokens),
			share(func(e event) int { return e.Miss }), share(func(e event) int { return e.Cut }),
			share(func(e event) int { return e.Exact }), share(func(e event) int { return e.Err }),
		} {
			fmt.Fprintf(t, "%d\t", n)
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
