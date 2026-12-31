package core

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// The index of another branch is a layer, see layer.go: only the files that differ from the disk. They are copies in .shrews/branches/NAME/files.
const (
	branchDir = "branches"
	// More differences than this need a clear wish: `shrews index` does not read them.
	maxDiffer = 20_000
)

// Branch is a branch that the current one will probably be merged with.
type Branch struct {
	Name  string
	Files int // that differ from the disk
}

func (x *Index) gitCmd(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", x.Root}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_NO_LAZY_FETCH=1") // it only reads, and never uses the network
	return cmd
}

func (x *Index) git(ctx context.Context, args ...string) (string, error) {
	return x.gitWith(ctx, "", args...)
}

func (x *Index) gitWith(ctx context.Context, index string, args ...string) (string, error) {
	cmd := x.gitCmd(ctx, args...)
	if index != "" {
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+index)
	}
	out, err := cmd.Output()
	if e := (*exec.ExitError)(nil); errors.As(err, &e) && len(e.Stderr) > 0 {
		err = fmt.Errorf("git %s: %s", args[0], bytes.TrimSpace(e.Stderr))
	}
	return strings.TrimSuffix(string(out), "\n"), err
}

func bare(ref string) string { return strings.TrimPrefix(ref, "origin/") }

// targets gives the main branch and the branch under the current one, the closest first. On main there is none.
// With all, the other local branches that are not merged into main follow.
func (x *Index) targets(ctx context.Context, all bool) (names []string) {
	if !fileExists(x.path(".git")) {
		return nil
	}
	current, _ := x.git(ctx, "symbolic-ref", "--short", "-q", "HEAD")
	top, _ := x.git(ctx, "symbolic-ref", "--short", "-q", "refs/remotes/origin/HEAD")
	for _, b := range []string{top, "origin/main", "origin/master", "main", "master"} {
		if _, err := x.git(ctx, "rev-parse", "-q", "--verify", b+"^{commit}"); b != "" && err == nil {
			top = b
			break
		}
		top = ""
	}
	if all {
		defer func() {
			out, _ := x.git(ctx, "for-each-ref", "--sort=-committerdate", "--no-merged="+cmp.Or(top, "HEAD"), "--format=%(refname:short)", "refs/heads")
			for b := range strings.FieldsSeq(out) {
				if b != current && !slices.Contains(names, b) {
					names = append(names, b)
				}
			}
		}()
	}
	if top != "" && bare(top) == current {
		return nil
	}
	if top != "" {
		names = []string{top}
	}
	if current == "" {
		return names
	}
	base, _ := x.git(ctx, "config", "branch."+current+".gh-merge-base") // the GitHub CLI has the same setting
	if base == "" {
		// Git does not keep the base. It is the branch that lacks the fewest commits of this one.
		out, _ := x.git(ctx, "for-each-ref", "--sort=-committerdate", "--count=50", "--format=%(ahead-behind:HEAD) %(refname:short)", "refs/heads", "refs/remotes")
		best := math.MaxInt
		for l := range strings.Lines(out) {
			f := strings.Fields(l)
			if len(f) != 3 || bare(f[2]) == current || !strings.Contains(f[2], "/") && f[2] == "origin" {
				continue
			}
			lacks, _ := strconv.Atoi(f[1])
			if isTop := bare(f[2]) == bare(top); lacks > 0 && (lacks < best || lacks == best && isTop) {
				best, base = lacks, f[2]
			}
		}
	}
	if base != "" && bare(base) != bare(top) {
		names = append([]string{base}, names...)
	}
	return names
}

// Branches makes the indexes of the other branches current, and deletes those that nobody needs.
func (x *Index) Branches(ctx context.Context) (out []Branch) {
	if x.base != nil {
		return nil // the main folder does this
	}
	keep := map[string]bool{}
	for _, name := range x.targets(ctx, x.allBranches(ctx)) {
		keep[url.PathEscape(name)] = true
		s, err := x.side(ctx, name, maxDiffer)
		if err != nil {
			x.Log("branch %s: %v", name, err)
			continue
		}
		hidden, _ := s.hidden(ctx)
		_ = s.Close()
		out = append(out, Branch{name, len(hidden)})
	}
	old := slices.DeleteFunc(listDir(filepath.Join(x.dir, branchDir), "*"), func(d string) bool {
		tree, ok := strings.CutPrefix(filepath.Base(d), treePrefix)
		return keep[filepath.Base(d)] || ok && x.allBranches(ctx) && fileExists(filepath.Join(x.Root, ".git", "worktrees", tree))
	})
	if len(old) == 0 || x.safe(ctx, "") != nil {
		return out
	}
	if unlock, err := x.lock(ctx, true); err == nil {
		defer unlock()
		for _, d := range old {
			_ = os.RemoveAll(d)
		}
	}
	return out
}

// safe tells if the folder of a branch belongs to Shrews. A repository can hold a link with this name,
// and then a write or a delete would change files in a different place.
func (x *Index) safe(ctx context.Context, name string) error {
	if !fileExists(x.path(".git")) {
		return errors.New("branches need a Git repository, and the index in its top folder")
	}
	if out, err := x.git(ctx, "ls-files", "-z", "--", ":(icase)"+dirName); err != nil || out != "" {
		return errors.Join(err, fmt.Errorf("the repository holds files in %s; remove them from Git to index other branches", dirName))
	}
	dir := filepath.Join(x.dir, branchDir)
	for _, d := range []string{dir, filepath.Join(dir, name), filepath.Join(dir, name, "files")} {
		if st, err := os.Lstat(d); err == nil && !st.IsDir() {
			return fmt.Errorf("%s is not a folder", d)
		}
	}
	return nil
}

// diffFile is a file that differs. An empty id: the file is not there on that side.
type diffFile struct{ old, new string }

// differ compares two commits, or a commit with the disk when there is one. A link or a submodule has no id.
func (x *Index) differ(ctx context.Context, commits ...string) (map[string]diffFile, error) {
	index := ""
	if len(commits) == 1 { // git diff writes the new times of files to its index, so it gets a copy
		p, err := x.git(ctx, "rev-parse", "--git-path", "index")
		if err != nil {
			return nil, err
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(x.Root, p)
		}
		tmp, err := os.MkdirTemp("", "shrews")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(tmp)
		index = filepath.Join(tmp, "index")
		// With a newer time than the original, Git trusts the time of a file that changed in the same second.
		st, err := os.Stat(p)
		if err == nil {
			var b []byte
			if b, err = os.ReadFile(p); err == nil {
				err = firstErr(os.WriteFile(index, b, 0o600), os.Chtimes(index, st.ModTime(), st.ModTime()))
			}
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) { // git worktree add --no-checkout makes no index
			return nil, err
		}
	}
	out, err := x.gitWith(ctx, index, slices.Concat([]string{"diff", "--raw", "-z", "--no-abbrev", "--no-renames", "--no-ext-diff", "--no-relative"}, commits, []string{"--"})...)
	if err != nil {
		return nil, err
	}
	fs := map[string]diffFile{}
	part := strings.Split(out, "\x00")
	for i := 0; i+1 < len(part); i += 2 { // :100644 100755 ID ID M, then the path
		f := strings.Fields(strings.TrimPrefix(part[i], ":"))
		if len(f) != 5 {
			return nil, fmt.Errorf("git diff: %q", part[i])
		}
		id := func(mode, id string) string {
			if strings.HasPrefix(mode, "100") {
				return id
			}
			return ""
		}
		fs[part[i+1]] = diffFile{id(f[0], f[2]), id(f[1], f[3])}
	}
	if len(commits) == 1 {
		return fs, x.unsure(ctx, commits[0], fs)
	}
	return fs, nil
}

// unsure adds the files that `git diff` does not look at, because of `git update-index --skip-worktree` or --assume-unchanged.
func (x *Index) unsure(ctx context.Context, commit string, fs map[string]diffFile) error {
	out, err := x.git(ctx, "ls-files", "-v", "-z")
	if err != nil {
		return err
	}
	found := map[string]bool{}
	for l := range strings.SplitSeq(out, "\x00") {
		if tag, p, ok := strings.Cut(l, " "); ok && (tag == "S" || tag != strings.ToUpper(tag)) && fileExists(filepath.Join(x.Root, filepath.FromSlash(p))) {
			found[p] = true
			fs[p] = diffFile{}
		}
	}
	if len(found) == 0 {
		return nil
	}
	out, err = x.git(ctx, "ls-tree", "-r", "-z", "--full-tree", commit)
	for l := range strings.SplitSeq(out, "\x00") { // 100644 blob ID, a tab, then the path
		if head, p, ok := strings.Cut(l, "\t"); ok && found[p] && strings.HasPrefix(head, "100") {
			fs[p] = diffFile{old: strings.Fields(head)[2]}
		}
	}
	return err
}

// blobs reads objects from Git. Larger ones than limit give nil.
func (x *Index) blobs(ctx context.Context, ids []string, limit int64, f func(i int, b []byte) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := x.gitCmd(ctx, "cat-file", "--batch")
	cmd.Stdin = strings.NewReader(strings.Join(ids, "\n") + "\n")
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	r := bufio.NewReader(out)
	read := func(i int) error {
		head, err := r.ReadString('\n')
		if err != nil {
			return err
		}
		h := strings.Fields(head)
		if len(h) != 3 {
			return fmt.Errorf("git has no object %s", strings.TrimSpace(head))
		}
		size, _ := strconv.ParseInt(h[2], 10, 64)
		var b []byte
		if size > limit {
			_, err = io.CopyN(io.Discard, r, size)
		} else {
			b = make([]byte, size)
			_, err = io.ReadFull(r, b)
		}
		if _, e := r.Discard(1); firstErr(err, e) != nil {
			return firstErr(err, e)
		}
		return f(i, b)
	}
	for i := range ids {
		if err = read(i); err != nil {
			cancel()
			break
		}
	}
	return firstErr(err, cmd.Wait())
}

// On answers questions as if a different branch were on the disk.
func (x *Index) On(ctx context.Context, name string) (*Index, error) {
	return x.full().side(ctx, name, math.MaxInt)
}

// side makes the index of another branch current.
func (x *Index) side(ctx context.Context, name string, most int) (*Index, error) {
	if err := x.safe(ctx, url.PathEscape(name)); err != nil {
		return nil, err
	}
	if _, err := x.git(ctx, "rev-parse", "-q", "--verify", "--end-of-options", name+"^{commit}"); err != nil {
		return nil, fmt.Errorf("no branch or commit %q", name)
	}
	dir := filepath.Join(x.dir, branchDir, url.PathEscape(name))
	s, err := x.layer(filepath.Join(dir, "files"), dir)
	if err != nil {
		return nil, err
	}
	s.refresh = func(ctx context.Context) (Stats, error) { return s.compare(ctx, name, most) }
	if _, err := s.compare(ctx, name, most); err != nil {
		return nil, errors.Join(err, s.Close())
	}
	return s, nil
}

// compare finds the files of a branch that differ from the disk.
func (s *Index) compare(ctx context.Context, name string, most int) (st Stats, err error) {
	x := s.base
	commit, err := x.git(ctx, "rev-parse", "-q", "--verify", "--end-of-options", name+"^{commit}")
	if err != nil {
		return st, err
	}
	var fs map[string]diffFile
	gen, err := x.settle(ctx, func() (err error) { fs, err = x.differ(ctx, commit); return err })
	if err != nil {
		return st, err
	}
	if len(fs) > most {
		return st, fmt.Errorf("%d files differ, so it has no index; a question with -in %s makes one", len(fs), name)
	}
	l, err := x.newLister(ctx)
	if err != nil {
		return st, err
	}
	hidden, want := map[string]bool{}, map[string]string{}
	for p, f := range fs {
		hidden[p] = true
		if f.old != "" && filepath.IsLocal(filepath.FromSlash(p)) && l.wants(p) {
			want[p] = fmt.Sprint(f.old, " ", l.max) // with a new limit, all files come again
		}
	}
	if !maps.Equal(copied(s.dir), want) {
		unlock, err := x.lock(ctx, true)
		if err != nil {
			return st, err
		}
		err = x.copyFiles(ctx, s.dir, want, l.max)
		unlock()
		if err != nil {
			return st, err
		}
	}
	if most > maxDiffer { // for a question
		fs, err := x.untracked(ctx)
		if err != nil {
			return st, err
		}
		for _, p := range fs {
			hidden[p] = true
			if !strings.HasSuffix(p, "/") {
				continue
			}
			in, err := x.files(ctx, "WHERE substr(path,1,length(?1))=?1", p) // a repository in this one
			if err != nil {
				return st, err
			}
			for _, f := range in {
				hidden[f.path] = true
			}
		}
	}
	s.own.follow(s)
	s.own.only = sortedKeys(want)
	st, err = s.own.Update(ctx, false)
	return st, firstErr(err, s.hide(ctx, hidden), s.fits(ctx, gen))
}

const blobList = "blobs.json"

// copied gives the files of a branch folder, with their Git ids.
func copied(dir string) map[string]string {
	m := map[string]string{}
	if b, err := os.ReadFile(filepath.Join(dir, blobList)); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

// copyFiles changes only the files with a new id. Without blobList, the last copy did not end, and it starts from zero.
func (x *Index) copyFiles(ctx context.Context, dir string, want map[string]string, limit int64) error {
	s, state, has := &Index{Root: filepath.Join(dir, "files")}, filepath.Join(dir, blobList), copied(dir)
	if len(has) == 0 {
		if err := os.RemoveAll(s.Root); err != nil {
			return err
		}
	}
	if err := os.Remove(state); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(s.Root, 0o755); err != nil {
		return err
	}
	for p := range has {
		if want[p] == "" {
			_ = os.Remove(s.path(p))
			for d := path.Dir(p); d != "." && os.Remove(s.path(d)) == nil; d = path.Dir(d) {
			}
		}
	}
	var paths, ids []string
	for _, p := range sortedKeys(want) {
		if has[p] != want[p] {
			id, _, _ := strings.Cut(want[p], " ")
			paths, ids = append(paths, p), append(ids, id)
		}
	}
	if err := x.blobs(ctx, ids, limit, func(i int, b []byte) error {
		to := s.path(paths[i])
		if b == nil { // too large
			_ = os.Remove(to)
			return nil
		}
		err := firstErr(os.MkdirAll(filepath.Dir(to), 0o755), os.WriteFile(to, b, 0o644))
		if err != nil && !errors.Is(err, syscall.ENOSPC) { // such as Docs and docs/ on a Mac
			x.Log("branch file left out: %v", err)
			return nil
		}
		return err
	}); err != nil {
		return err
	}
	b, err := json.Marshal(want)
	return firstErr(err, os.WriteFile(state, b, 0o644))
}

// untracked gives the files that no branch has.
func (x *Index) untracked(ctx context.Context) ([]string, error) {
	out, err := x.git(ctx, "ls-files", "-z", "-o", "--exclude-standard")
	return strings.Split(out, "\x00"), err
}

// merge tells what a merge of a branch into the current one can break. ref = "": the base, or main.
func (x *Index) merge(ctx context.Context, w *meter, ref string, n int) error {
	if ref == "" {
		ts := x.targets(ctx, false)
		if len(ts) == 0 {
			fmt.Fprintln(w, "nothing to merge: this is the main branch, or there is no Git repository. For a different branch: merge BRANCH")
			return nil
		}
		ref = ts[0]
	}
	s, err := x.On(ctx, ref)
	if err != nil {
		return err
	}
	defer s.Close()
	base, err := x.git(ctx, "merge-base", "HEAD", ref)
	if err != nil || base == "" {
		return fmt.Errorf("%s has no commit in common with the current branch", ref)
	}
	ours, err := x.differ(ctx, base)
	if err != nil {
		return err
	}
	fresh, err := x.untracked(ctx)
	if err != nil {
		return err
	}
	for _, p := range fresh {
		if p != "" {
			ours[p] = diffFile{}
		}
	}
	theirs, err := x.differ(ctx, base, ref)
	if err != nil {
		return err
	}
	commits, _ := x.git(ctx, "rev-list", "--count", "HEAD.."+ref)
	fmt.Fprintf(w, "merge %s into the current branch: %s commits, %d files changed there, %d here, since %.10s\n", ref, commits, len(theirs), len(ours), base)
	if commits == "0" {
		fmt.Fprintln(w, "it has nothing new")
		return nil
	}
	a, err := x.changes(ctx, ours, true)
	if err != nil {
		return err
	}
	b, err := x.changes(ctx, theirs, false)
	if err != nil {
		return err
	}
	x.conflicts(ctx, w, ref)

	var lines []string
	for k, c := range a {
		if d, ok := b[k]; ok && c.newText != d.newText {
			lines = append(lines, fmt.Sprintf("  %s%s %s | there: %s\n", k.file, c.line(), k.name, d.what()))
		}
	}
	section(w, "changed on both sides", lines, n)
	for _, r := range []struct {
		title  string
		from   map[defKey]edit
		index  *Index
		inside map[string]diffFile
	}{{"changed there, used in files that you changed [syntax]", b, x, ours}, {"changed here, used in files that they changed [syntax]", a, s, theirs}} {
		lines = nil
		for k, c := range r.from {
			if c.old == nil || c.new != nil && c.old.Sig == c.new.Sig {
				continue // new, or its users see no difference
			}
			uses, _, err := r.index.Uses(ctx, k.name)
			if err != nil {
				return err
			}
			var at []string
			for _, u := range uses {
				if _, ok := r.inside[u.File]; ok && family(langOf(u.File, nil)) == family(langOf(k.file, nil)) && len(at) < 5 {
					at = append(at, fmt.Sprintf("%s:%d", u.File, u.Line))
				}
			}
			if len(at) > 0 {
				lines = append(lines, fmt.Sprintf("  %s%s %s: %s\n    used at %s\n", k.file, c.line(), k.name, c.what(), strings.Join(at, " ")))
			}
		}
		section(w, r.title, lines, n)
	}
	return nil
}

func section(w *meter, title string, lines []string, n int) {
	slices.Sort(lines)
	fmt.Fprintf(w, "%s: %d\n%s", title, len(lines), strings.Join(lines[:min(n, len(lines))], ""))
	more(w, n, len(lines))
}

// conflicts asks Git for the files that it cannot merge. The new objects go to a temporary folder, not to the repository.
func (x *Index) conflicts(ctx context.Context, w io.Writer, ref string) {
	tmp, err := os.MkdirTemp("", "shrews")
	if err != nil {
		return
	}
	defer os.RemoveAll(tmp)
	objects, _ := x.git(ctx, "rev-parse", "--git-path", "objects")
	if !filepath.IsAbs(objects) {
		objects = filepath.Join(x.Root, objects)
	}
	cmd := x.gitCmd(ctx, "merge-tree", "--write-tree", "--name-only", "--no-messages", "-z", "HEAD", ref)
	cmd.Env = append(cmd.Env, "GIT_OBJECT_DIRECTORY="+tmp, "GIT_ALTERNATE_OBJECT_DIRECTORIES="+objects)
	out, err := cmd.Output()
	var e *exec.ExitError
	if err != nil && (!errors.As(err, &e) || e.ExitCode() != 1) {
		fmt.Fprintln(w, "files with a text conflict: not known, this needs Git 2.38")
		return
	}
	files := slices.DeleteFunc(strings.Split(string(out), "\x00")[1:], func(s string) bool { return s == "" })
	fmt.Fprintf(w, "files with a text conflict: %d (only committed changes)\n", len(files))
	for _, f := range files {
		fmt.Fprintln(w, " ", f)
	}
}

type defKey struct {
	file, name string
	n          int // for several definitions with one name
}

// edit is a definition before and after. nil = it is not there.
type edit struct {
	old, new         *Def
	oldText, newText string // without the definitions inside
}

func (c edit) line() string {
	if c.new == nil {
		return ""
	}
	return ":" + strconv.Itoa(c.new.Line)
}

func (c edit) what() string {
	switch {
	case c.new == nil:
		return "removed"
	case c.old == nil:
		return "added"
	case c.old.Sig != c.new.Sig:
		return c.old.Sig + " -> " + c.new.Sig
	}
	return "body changed"
}

// changes compares the definitions of files. With disk, the new version is on the disk.
func (x *Index) changes(ctx context.Context, fs map[string]diffFile, disk bool) (map[defKey]edit, error) {
	type job struct {
		file  string
		after bool
	}
	var jobs []job
	var ids []string
	out := map[defKey]edit{}
	add := func(file string, after bool, src []byte) {
		for k, d := range parts(file, src) {
			c := out[k]
			if after {
				c.new, c.newText = d.def, d.text
			} else {
				c.old, c.oldText = d.def, d.text
			}
			out[k] = c
		}
	}
	for _, p := range sortedKeys(fs) {
		if extLang[strings.ToLower(path.Ext(p))] == "" {
			continue
		}
		if fs[p].old != "" {
			jobs, ids = append(jobs, job{p, false}), append(ids, fs[p].old)
		}
		if disk {
			if b, err := os.ReadFile(x.path(p)); err == nil {
				add(p, true, b)
			} else if strings.Trim(fs[p].new, "0") != "" { // a sparse checkout does not have it
				jobs, ids = append(jobs, job{p, true}), append(ids, fs[p].new)
			}
		} else if fs[p].new != "" {
			jobs, ids = append(jobs, job{p, true}), append(ids, fs[p].new)
		}
	}
	if len(ids) > 0 {
		if err := x.blobs(ctx, ids, maxFileSize, func(i int, b []byte) error { add(jobs[i].file, jobs[i].after, b); return nil }); err != nil {
			return nil, err
		}
	}
	maps.DeleteFunc(out, func(_ defKey, c edit) bool { return c.old != nil && c.new != nil && c.oldText == c.newText })
	return out, nil
}

type part struct {
	def  *Def
	text string
}

// parts gives the definitions of a file. The text of a type does not have its methods, so a change of one is not a change of the type.
func parts(file string, src []byte) map[defKey]part {
	src = bytes.ReplaceAll(src, []byte("\r\n"), []byte("\n")) // the disk can have other line ends than Git
	ds, _, err := parse(langOf(file, src), src)
	if err != nil {
		return nil
	}
	out := map[defKey]part{}
	slices.SortStableFunc(ds, func(a, b Def) int { return cmp.Or(a.startByte-b.startByte, b.endByte-a.endByte) })
	end := 0 // of the function around the next definition
	var top []Def
	for _, d := range ds {
		if d.startByte >= end { // a local variable is a part of its function
			if top = append(top, d); !isType(d.Kind) {
				end = d.endByte
			}
		}
	}
	for i := range top {
		d := &top[i]
		k := defKey{file: file, name: d.full()}
		for _, ok := out[k]; ok; _, ok = out[k] {
			k.n++
		}
		var b strings.Builder
		at := d.startByte
		for _, in := range top[i+1:] {
			if in.startByte >= d.endByte {
				break
			}
			if in.startByte >= at {
				b.Write(src[at:in.startByte])
				at = in.endByte
			}
		}
		b.Write(src[min(at, d.endByte):d.endByte])
		out[k] = part{d, b.String()}
	}
	return out
}
