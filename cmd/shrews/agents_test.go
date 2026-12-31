package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallAgents(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // Windows
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", filepath.Join(home, "other"))
	call := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := run(t.Context(), append([]string{"agents"}, args...), nil, &out, &out)
		return out.String(), err
	}
	if _, err := call("-install"); err == nil {
		t.Error("no agent gives no error")
	}
	if _, err := call("-bad"); err == nil {
		t.Error("a bad option gives no error")
	}
	text, err := call()
	if err != nil {
		t.Fatal(err)
	}
	head, text, ok := strings.Cut(text, "\n---\n\n") // the start of a skill is not for CLAUDE.md
	if !ok || !strings.HasPrefix(head, "---\nname: shrews\ndescription: ") || !strings.HasPrefix(text, "## Code search") {
		t.Errorf("not a skill: %s", head)
	}
	claude, codex := filepath.Join(home, ".claude", "CLAUDE.md"), filepath.Join(home, "other", "AGENTS.md")
	if err := os.Mkdir(filepath.Dir(claude), 0o755); err != nil {
		t.Fatal(err)
	}
	check := func(file, want, said string) {
		t.Helper()
		out, err := call("-install")
		if err != nil || !strings.Contains(out, said) {
			t.Errorf("%v, no %q in %s", err, said, out)
		}
		if b, err := os.ReadFile(file); err != nil || string(b) != want {
			t.Errorf("%v, got\n%s\nwant\n%s", err, b, want)
		}
	}
	check(claude, text, "– Codex: no folder")
	check(claude, text, "is up to date")

	if err := os.Mkdir(filepath.Dir(codex), 0o755); err != nil {
		t.Fatal(err)
	}
	dotfile := filepath.Join(home, "dotfile.md")
	if err := os.WriteFile(dotfile, []byte("# Mine\n<!-- START -->\n"+text+"<!-- END -->\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dotfile, codex); err != nil {
		t.Skip(err)
	}
	check(dotfile, "# Mine\n<!-- START -->\n"+text+"<!-- END -->\n", "✓ Codex")
	if err := os.WriteFile(dotfile, []byte("# Mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	check(dotfile, "# Mine\n\n"+text, "✓ Codex: wrote")
	if st, err := os.Lstat(codex); err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link is gone: %v", err)
	}
	if err := os.WriteFile(dotfile, []byte("## Code search: shrews\nmine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := call("-install"); err == nil || !strings.Contains(err.Error(), "changed by hand") {
		t.Error(err)
	}
	if b, _ := os.ReadFile(dotfile); string(b) != "## Code search: shrews\nmine\n" {
		t.Errorf("a file with an error changed: %s", b)
	}
}

func TestPutSection(t *testing.T) {
	const title, text = "## Code search: shrews\n", "## Code search: shrews\n\nnew\n- Labels: new\n"
	const old = title + "\nold\n- Labels: old\n"
	for _, c := range []struct{ name, in, want string }{
		{"old text, own lines below", "# A\n\n" + old + "\n### My order\nx\n\n# B\n", "# A\n\n" + text + "\n### My order\nx\n\n# B\n"},
		{"two times", "a\n" + old + "b\n" + old + "c\n", "a\n" + text + "b\nc\n"},
		{"Windows lines", "a\r\n" + strings.ReplaceAll(old, "\n", "\r\n") + "b\r\n", "a\r\n" + text + "b\r\n"},
		{"no newline at the end", strings.TrimSuffix(old, "\n"), text},
		{"end is gone, other title", title + "x\n# B\n- Labels: mine\n", ""},
		{"end is gone", title + "x\n", ""},
	} {
		if got, err := putSection(c.in, text); got != c.want || (err != nil) != (c.want == "") {
			t.Errorf("%s: %v, got\n%s", c.name, err, got)
		}
	}
}
