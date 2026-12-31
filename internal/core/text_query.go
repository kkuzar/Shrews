package core

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/sourcegraph/zoekt/query"
)

// Keep quoted filter values and escaped spaces in the same word.
var searchWord = regexp.MustCompile(`(?:[^ \t\r\n"\\]|\\.|"(?:[^"\\]|\\.)*"|["\\])+`)

// textPattern separates the usual filters from a bare pattern. Leave explicit
// Zoekt expressions (quoted terms, boolean operators, scoped searches) intact.
func textPattern(q string) (pattern, filters string, pieces bool) {
	var text, scope strings.Builder
	end := 0
	for _, span := range searchWord.FindAllStringIndex(q, -1) {
		word := q[span[0]:span[1]]
		gap := q[end:span[0]]
		end = span[1]
		key, _, colon := strings.Cut(strings.TrimPrefix(word, "-"), ":")
		if colon {
			switch strings.TrimLeft(key, "(-") {
			case "file", "f", "lang", "case", "repo", "r", "branch", "b", "type", "t", "archived", "public", "fork":
				if strings.HasPrefix(key, "(") {
					return "", "", false
				}
				scope.WriteByte(' ')
				scope.WriteString(word)
				continue
			case "content", "c", "sym", "regex":
				return "", "", false
			}
			if strings.HasPrefix(key, "meta.") {
				return "", "", false
			}
		}
		if word == "or" || strings.HasPrefix(word, "-") || strings.HasPrefix(word, `"`) {
			return "", "", false
		}
		if text.Len() > 0 {
			text.WriteString(gap)
			pieces = true
		}
		text.WriteString(word)
	}
	return text.String(), scope.String(), pieces
}

var escapeQuery = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

func (x *Index) searchText(ctx context.Context, q string) (hits []Hit, partial bool, note string, err error) {
	pattern, filters, pieces := textPattern(q)
	var parsed query.Q
	if pattern == "" {
		parsed, err = query.Parse(q)
	} else {
		// Give Zoekt one regex atom, including spaces, without changing its
		// case handling or letting parentheses become query operators.
		parse := func(s string) (query.Q, error) {
			return query.Parse(`regex:"` + escapeQuery.Replace(s) + `"` + filters)
		}
		parsed, err = parse(pattern)
		if err != nil {
			parsed, err = parse(regexp.QuoteMeta(pattern))
			note = "invalid regex, searched for literal text"
			pieces = false
		}
	}
	if err != nil {
		return nil, false, "", fmt.Errorf("bad search query: %w", err)
	}
	hits, partial, err = x.textParts(ctx, parsed)
	// A match in any visible file wins. Never broaden a partial answer.
	if pieces && err == nil && !partial && len(hits) == 0 {
		// A valid regex can have invalid pieces, e.g. a group with spaces.
		if split, e := query.Parse(q); e == nil {
			hits, partial, err = x.textParts(ctx, split)
			note = "no match for the whole regex, searched for separate terms in the same file"
		}
	}
	return hits, partial, note, err
}

var simpleFile = regexp.MustCompile(`^file:(\^?[a-zA-Z0-9_./-]+)$`)

func fileFilter(args []string) *regexp.Regexp {
	if len(args) < 2 || args[0] != "s" && args[0] != "search" {
		return nil
	}
	q := strings.Join(args[1:], " ")
	if strings.Contains(q, "-in") || strings.ContainsAny(q, "\"\\") {
		return nil
	}
	_, filters, _ := textPattern(q)
	for _, f := range strings.Fields(filters) {
		if m := simpleFile.FindStringSubmatch(f); m != nil {
			// A superset is safe. Zoekt still applies the full query and case rules.
			re, _ := regexp.Compile("(?i)" + m[1])
			return re
		}
	}
	return nil
}

// Prepare returns a borrowed view for one question. Narrow text searches read
// current files directly, without changing the persistent index or its scope.
func (x *Index) Prepare(ctx context.Context, args []string) (*Index, error) {
	if re := fileFilter(args); re != nil && x.own == nil && x.only == nil {
		start := time.Now()
		l, err := x.listMatching(ctx, re.MatchString)
		if err != nil {
			return nil, err
		}
		var size int64
		for _, file := range l.files {
			size += file.size
		}
		if len(l.files) <= maxOverlay && size <= 24<<20 {
			live := make([]fileInfo, 0, len(l.files))
			for _, name := range sortedKeys(l.files) {
				live = append(live, l.files[name])
			}
			x.record("update", event{Files: len(live), List: time.Since(start).Milliseconds()}, start, nil)
			return &Index{Root: x.Root, dir: x.dir, db: x.db, Version: x.Version, live: live}, nil
		}
	}
	_, err := x.Update(ctx, false)
	return x, err
}
