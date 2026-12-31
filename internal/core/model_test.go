package core

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// These tests make random cases and compare the program with a simple model that is slow but clearly right.
// SHREWS_CASES=10 makes 10 times as many, and a failure names its seed.
func cases(t *testing.T, usual int, f func(t *testing.T, r *rand.Rand)) {
	if n, err := strconv.Atoi(os.Getenv("SHREWS_CASES")); err == nil {
		usual *= n
	}
	for part := range 4 {
		t.Run(fmt.Sprint(part), func(t *testing.T) {
			t.Parallel()
			for seed := part; seed < usual; seed += 4 {
				if f(t, rand.New(rand.NewPCG(uint64(seed), 1))); t.Failed() {
					t.Fatalf("seed %d", seed)
				}
			}
		})
	}
}

func pick[T any](r *rand.Rand, vs ...T) T { return vs[r.IntN(len(vs))] }

// Packed uses give back the same uses, and a name is in the last block whose first name is not after it.
func TestModelPack(t *testing.T) {
	cases(t, 200, func(t *testing.T, r *rand.Rand) {
		var us []use
		for range r.IntN(4000) {
			line, lines := 0, []int{}
			for range 1 + r.IntN(4) {
				line += r.IntN(pick(r, 3, 300, 1<<20))
				lines = append(lines, line)
			}
			name := strings.Repeat(pick(r, "a", "b", "é", "Z", "_"), 1+r.IntN(pick(r, 3, 40)))
			us = append(us, use{name, int64(r.IntN(pick(r, 5, 1<<40))), r.IntN(200), r.IntN(2) == 0, packLines(lines)})
		}
		show := func(u use) string { return fmt.Sprint(u.name, u.file, u.def, u.call, u.lines(), u.n()) }
		want := map[string][]string{}
		for _, u := range us {
			want[u.name] = append(want[u.name], show(u))
		}
		s := encode(slices.Clone(us))
		for name, w := range want {
			var got []string
			i, ok := slices.BinarySearchFunc(s.blocks, name, func(b block, n string) int { return cmp.Compare(b.first, n) })
			if !ok {
				i--
			}
			decode(s.blocks[i].data, name, func(u use) { got = append(got, show(u)) })
			slices.Sort(got)
			slices.Sort(w)
			if !slices.Equal(got, w) {
				t.Errorf("%s: %v, not %v", name, got, w)
			}
		}
	})
}

// The Lean model of proofs/Shrews.lean makes the same bytes, so its proofs are about this format.
func TestProofVectors(t *testing.T) {
	b, err := os.ReadFile("../../proofs/vectors.txt")
	if err != nil {
		t.Fatal(err)
	}
	numbers := func(s string) (out []int) {
		for n := range strings.SplitSeq(s, ",") {
			v, err := strconv.Atoi(n)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, v)
		}
		return out
	}
	text := func(s string) string {
		var b []byte
		for _, n := range numbers(s) {
			b = append(b, byte(n))
		}
		return string(b)
	}
	ls := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	for _, l := range ls {
		in, out, _ := strings.Cut(l, " = ")
		var us []use
		for f := range strings.FieldsSeq(in) {
			p := strings.Split(f, ":")
			key := numbers(p[2])[0]
			us = append(us, use{text(p[0]), int64(numbers(p[1])[0]), key / 2, key%2 == 1, packLines(numbers(p[3]))})
		}
		got := ""
		for _, b := range encode(us).blocks {
			got += string(b.data)
		}
		if out != "" && got != text(out) || out == "" && got != "" {
			t.Errorf("%.80s: % x", l, got)
		}
	}
	if len(ls) < 4 {
		t.Error("too few cases")
	}
}

// resolve follows its rules: the closest place with a definition of the right class decides.
func TestModelResolve(t *testing.T) {
	cases(t, 3000, func(t *testing.T, r *rand.Rand) {
		g := newWeb()
		for f := range int64(6) {
			g.files[f] = source{dir: int32(f / 2), fam: uint8(r.IntN(5) / 4)}
		}
		for i := range int32(r.IntN(14)) {
			f := r.IntN(6)
			g.nodes = append(g.nodes, node{at: i, name: 1 + int32(r.IntN(2)), parent: int32(r.IntN(3)), dir: g.files[int64(f)].dir, file: int32(f),
				fam: g.files[int64(f)].fam, class: uint8(r.IntN(2))})
		}
		all := slices.Clone(g.nodes)
		g.sort()
		for range 20 {
			name, file, parent, call := 1+int32(r.IntN(2)), int64(r.IntN(6)), int32(r.IntN(3)), r.IntN(2) == 0
			fit := func(ok func(n node) bool) (out []node) {
				for _, n := range all {
					if n.name == name && n.fam == g.files[file].fam && ok(n) {
						out = append(out, n)
					}
				}
				return out
			}
			class := uint8(classType)
			if call && len(fit(func(n node) bool { return n.class == classFunc })) > 0 {
				class = classFunc
			}
			want, unsure := int32(-1), false
			for _, near := range []func(node) bool{
				func(n node) bool { return int64(n.file) == file }, func(n node) bool { return n.dir == g.files[file].dir }, func(node) bool { return true },
			} {
				ds := fit(func(n node) bool { return n.class == class && near(n) })
				if len(ds) == 0 {
					continue
				}
				if len(ds) > 1 {
					ds = slices.DeleteFunc(ds, func(n node) bool { return parent == 0 || n.parent != parent })
				}
				if unsure = len(ds) != 1; !unsure {
					want = ds[0].at
				}
				break
			}
			got, at := int32(-1), (*node)(nil)
			at, several := g.resolve(name, file, parent, call)
			if at != nil {
				got = at.at
			}
			if got != want || several != unsure {
				t.Errorf("name %d file %d parent %d call %v: %d %v, not %d %v in %+v", name, file, parent, call, got, several, want, unsure, all)
			}
		}
	})
}

var modelNames = []string{"Alpha", "Beta", "gamma", "Box", "Close"}

func randomFile(r *rand.Rand) string {
	if r.IntN(12) == 0 {
		return pick(r, "", "\n", "package", "\x00\x01")
	}
	s := "package p\n\n"
	for range r.IntN(5) {
		switch a, b := pick(r, modelNames...), pick(r, modelNames...); r.IntN(5) {
		case 0:
			s += "type " + a + " struct{ x " + b + " }\n"
		case 1:
			s += "func (b " + a + ") " + b + "() { b." + pick(r, modelNames...) + "() }\n"
		case 2:
			s += "var " + a + " = " + b + "\n"
		default:
			s += "// " + b + " text\nfunc " + a + "() {\n\t" + b + "()\n\t" + pick(r, modelNames...) + "()\n}\n"
		}
	}
	return s
}

// answers asks all questions about all names. The order of equal results is free.
func answers(t *testing.T, x *Index, more ...string) string {
	t.Helper()
	var out []string
	for _, n := range append([]string{"p.go", "text"}, modelNames...) {
		for _, cmd := range []string{"show", "refs", "calls", "find", "s"} {
			if cmd == "find" && len(more) > 0 && n != "text" {
				continue
			}
			got, _, _ := strings.Cut(ask(t, x, append([]string{cmd, n, "-n", "1000"}, more...)...), "similar:") // 5 of the best, perhaps of many equal ones
			ls := strings.Split(got, "\n")
			ls = slices.DeleteFunc(ls, func(l string) bool { return l == "" || strings.HasPrefix(l, "also: ") }) // one of several
			slices.Sort(ls)
			out = append(out, cmd+" "+n+"\n"+strings.Join(ls, "\n"))
		}
	}
	return strings.Join(out, "\n\n")
}

func firstDiff(a, b string) string {
	for i, s := range strings.Split(a, "\n\n") {
		if o := strings.Split(b, "\n\n")[i]; s != o {
			return "got " + s + "\n\nwant " + o
		}
	}
	return ""
}

// fresh makes a new index of a commit, or of the disk, in a new folder.
func (r gitRepo) fresh(commit string) *Index {
	r.t.Helper()
	x := opened(r.t)
	if commit != "" {
		r.do("--work-tree="+x.Root, "restore", "--source="+commit, "--worktree", "--", ":/")
	} else {
		for _, p := range strings.Split(strings.TrimSpace(r.do("ls-files", "-co", "--exclude-standard")), "\n") {
			if b, err := os.ReadFile(filepath.Join(r.Root, p)); err == nil {
				write(r.t, x.Root, p, string(b))
			}
		}
	}
	update(r.t, x, true)
	return x
}

// After any edits, commits and changes of the branch, the index answers as a new one, -in as a checkout of that branch,
// and a worktree that shares the index as one with its own.
func TestModelIndex(t *testing.T) {
	cases(t, 2, func(t *testing.T, r *rand.Rand) {
		g := gitSetup(t)
		files := []string{"p.go", "a/p.go", "a/q.go", "b/r.go", "b"}
		branches := []string{"main"}
		update(t, g.Index, true)
		if err := g.SetBranches(t.Context(), true); err != nil {
			t.Fatal(err)
		}
		tree := g.worktree(fmt.Sprint("tree", r.Uint32()))
		edit := func(g gitRepo) {
			for range r.IntN(4) {
				p := pick(r, files...)
				full := filepath.Join(g.Root, p)
				if st, err := os.Stat(full); r.IntN(4) == 0 || err == nil && st.IsDir() {
					_ = os.RemoveAll(full)
					continue
				}
				if st, err := os.Stat(filepath.Dir(full)); err == nil && !st.IsDir() {
					_ = os.Remove(filepath.Dir(full))
				}
				write(t, g.Root, p, randomFile(r))
			}
		}
		for step := range 12 {
			edit(g)
			switch r.IntN(4) {
			case 0:
				g.do("add", "-A")
				g.do("commit", "-q", "--allow-empty", "-m", "x")
			case 1:
				b := fmt.Sprint("b", step)
				branches = append(branches, b)
				g.do("checkout", "-qb", b)
			case 2:
				g.do("add", "-A")
				g.do("commit", "-q", "--allow-empty", "-m", "x")
				g.do("checkout", "-q", pick(r, branches...))
			}
			update(t, g.Index, r.IntN(2) == 0)
			if a, b := answers(t, g.Index), answers(t, g.fresh("")); a != b {
				t.Errorf("step %d: %s", step, firstDiff(a, b))
				return
			}
			if edit(tree); r.IntN(3) == 0 {
				tree.do("add", "-A")
				tree.do("commit", "-q", "--allow-empty", "-m", "x")
			} else if r.IntN(4) == 0 {
				tree.do("reset", "-q", "--hard", pick(r, branches...))
			}
			update(t, tree.Index, false)
			if a, b := answers(t, tree.Index, "-n", "1000"), answers(t, tree.fresh(""), "-n", "1000"); a != b {
				t.Errorf("step %d, worktree: %s", step, firstDiff(a, b))
				return
			}
			b := pick(r, branches...)
			if a, b := answers(t, g.Index, "-in", b), answers(t, g.fresh(b), "-in", ""); a != b {
				t.Errorf("step %d, another branch: %s", step, firstDiff(a, b))
				return
			}
		}
	})
}
