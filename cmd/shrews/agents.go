package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// installAgents puts text in the instruction file that Claude Code and Codex read for all repositories.
func installAgents(out io.Writer, text string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	found := false
	for _, a := range []struct{ name, env, dir, file string }{
		{"Claude Code", "CLAUDE_CONFIG_DIR", ".claude", "CLAUDE.md"}, {"Codex", "CODEX_HOME", ".codex", "AGENTS.md"},
	} {
		dir := os.Getenv(a.env)
		if dir == "" {
			dir = filepath.Join(home, a.dir)
		}
		file := filepath.Join(dir, a.file)
		if !exists(dir, ".") {
			fmt.Fprintf(out, "– %s: no folder %s\n", a.name, dir)
			continue
		}
		found = true
		b, err := os.ReadFile(file)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		s, err := putSection(string(b), text)
		if err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		if s == string(b) {
			fmt.Fprintf(out, "✓ %s: %s is up to date\n", a.name, file)
			continue
		}
		if err := os.WriteFile(file, []byte(s), 0o644); err != nil { // it follows a link to the dotfiles of the user
			return err
		}
		fmt.Fprintf(out, "✓ %s: wrote %s. Start a new session to use it\n", a.name, file)
	}
	if !found {
		return errors.New("found no Claude Code and no Codex; for a different agent, save the output of `shrews agents` as a skill")
	}
	return nil
}

// putSection replaces the text of an earlier version, from its title to its line "- Labels:", or adds text at the end.
// All other lines stay, also those that the user wrote below the section.
func putSection(old, text string) (string, error) {
	title, _, _ := strings.Cut(text, "\n")
	var kept strings.Builder
	at, in := -1, false
	for l := range strings.Lines(old) {
		switch line := strings.TrimRight(l, "\r\n"); {
		case in && strings.HasPrefix(line, "#"):
			return "", fmt.Errorf("the section %q was changed by hand; delete it, then try again", title)
		case line == title:
			if in = true; at < 0 {
				at = kept.Len()
			}
		case in:
			in = !strings.HasPrefix(line, "- Labels:")
		default:
			kept.WriteString(l)
		}
	}
	if in {
		return "", fmt.Errorf("the section %q was changed by hand; delete it, then try again", title)
	}
	s := kept.String()
	if at >= 0 {
		return s[:at] + text + s[at:], nil
	}
	if s != "" {
		s = strings.TrimRight(s, "\r\n") + "\n\n"
	}
	return s + text, nil
}
