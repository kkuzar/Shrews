package core

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func logLines(t *testing.T, x *Index) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(x.Root, dirName, logName))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func report(t *testing.T, x *Index) string {
	t.Helper()
	var b bytes.Buffer
	if err := x.Report(&b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// The word zebra is in each place that Shrews reads: paths, names, source, settings, questions, errors and the version.
func TestLogHasOnlyNumbers(t *testing.T) {
	root := filepath.Join(t.TempDir(), "zebra")
	write(t, root, "zebra/zebra.go", "package zebra\n\n// Zebra is zebra.\nfunc Zebra() { ZebraTwo() }\nfunc ZebraTwo() {}\n")
	write(t, root, ConfigName, "exclude zebra.txt\n")
	x, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	x.Version = "v1.2.3-zebra"
	update(t, x, true)
	for _, c := range []string{"s", "find", "show", "refs", "calls", "zebra"} {
		for _, q := range []string{"Zebra", "zebra/zebra.go", "nozebra", "zebra["} {
			_ = x.Run(t.Context(), &bytes.Buffer{}, []string{c, q})
		}
	}
	_, _ = x.Graph(t.Context(), "zebra", "zebra", 1, 1)
	if x.ImportSCIP(t.Context(), "zebra.scip") == nil {
		t.Error("a missing SCIP file gives no error")
	}
	write(t, root, ConfigName, "zebra zebra\n")
	if _, err := x.Update(t.Context(), false); err == nil {
		t.Error("a bad configuration gives no error")
	}

	seen := map[int]bool{}
	for _, l := range logLines(t, x) {
		var m map[string]int // text in a value is an error
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("%s: %v", l, err)
		}
		seen[m["cmd"]] = true
	}
	for i, c := range logCmds {
		if !seen[i] {
			t.Errorf("no line for %s", c)
		}
	}
	r := report(t, x)
	has(t, r, "1.2.3", "refs", "calls")
	hasNot(t, strings.ToLower(r), "zebra", strings.ToLower(filepath.Base(filepath.Dir(root))))
}

func TestLogValues(t *testing.T) {
	x := setup(t)
	x.Version = "v1.2.3"
	update(t, x, true)
	if err := x.DeleteLog(); err != nil {
		t.Fatal(err)
	}
	last := func() (e event) {
		t.Helper()
		ls := logLines(t, x)
		if err := json.Unmarshal([]byte(ls[len(ls)-1]), &e); err != nil {
			t.Fatal(err)
		}
		return e
	}
	ask(t, x, "show", "nothing_has_this_name")
	if e := last(); e.Miss != 1 || e.Err != 0 || e.Version != 1002003 || logCmds[e.Cmd] != "show" {
		t.Errorf("%+v", e)
	}
	ask(t, x, "s", "func", "-n", "1")
	if e := last(); e.Miss != 0 || e.Cut != 1 || e.Tokens == 0 {
		t.Errorf("%+v", e)
	}
	_ = x.Run(t.Context(), &bytes.Buffer{}, []string{"s", "["})
	if e := last(); e.Err != 1 {
		t.Errorf("%+v", e)
	}
	has(t, report(t, x), "1.2.3", "50")

	t.Setenv("SHREWS_LOG", "off")
	n := len(logLines(t, x))
	ask(t, x, "show", "nothing_has_this_name")
	if len(logLines(t, x)) != n {
		t.Error("SHREWS_LOG=off still writes")
	}
	t.Setenv("SHREWS_LOG", "")

	p := filepath.Join(x.Root, dirName, logName)
	if err := os.WriteFile(p, bytes.Repeat([]byte("\n"), maxLog+1), 0o600); err != nil {
		t.Fatal(err)
	}
	ask(t, x, "s", "func")
	if n := len(logLines(t, x)); n != 1 {
		t.Errorf("%d lines after the rotation", n)
	}
	if err := x.DeleteLog(); err != nil {
		t.Fatal(err)
	}
	if fileExists(p) || fileExists(p+".old") {
		t.Error("DeleteLog leaves a file")
	}
	hasNot(t, report(t, x), "1.2.3")
}
