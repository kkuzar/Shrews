package core

import (
	"regexp"
	"slices"
)

var (
	docPath       = regexp.MustCompile(`(?i)\.(md|mdx|rst|txt|adoc|html?)$`)
	generatedPath = regexp.MustCompile(`(?i)(^|[/._-])(gen|generated|pb|min)([/._-]|$)`)
	testPath      = regexp.MustCompile(`(?i)(^|[/._-])(tests?|specs?|__tests__)([/._-]|$)|Test\.(java|kt)$`)
	declaration   = regexp.MustCompile(`^(?:(?:pub(?:\(crate\))?|async|public|private|static|export|default|unsafe) )*(?:func|fn|def|type|struct|class|interface|enum|trait|function|const|mod)\b`)
)

// Keep each file together and preserve Zoekt's order within each group.
// Path and line hints also work for files without a syntax index.
func rankText(hits []Hit) {
	var groups [5][]Hit
	for rest := hits; len(rest) > 0; {
		path := rest[0].Path
		n := 1
		for n < len(rest) && rest[n].Path == path {
			n++
		}
		file := rest[:n]
		rank := 1
		switch {
		case docPath.MatchString(path):
			rank = 4
		case generatedPath.MatchString(path):
			rank = 3
		case testPath.MatchString(path):
			rank = 2
		case slices.ContainsFunc(file, func(h Hit) bool { return declaration.MatchString(h.Text) }):
			rank = 0
		}
		groups[rank] = append(groups[rank], file...)
		rest = rest[n:]
	}
	for _, group := range groups {
		hits = hits[copy(hits, group):]
	}
}
