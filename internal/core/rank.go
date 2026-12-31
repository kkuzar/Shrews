package core

import "regexp"

var (
	docPath       = regexp.MustCompile(`(?i)\.(md|mdx|rst|txt|adoc|html?)$`)
	generatedPath = regexp.MustCompile(`(?i)(^|[/._-])(gen|generated|pb|min)([/._-]|$)`)
	testPath      = regexp.MustCompile(`(?i)(^|[/._-])(tests?|specs?|__tests__)([/._-]|$)|Test\.(java|kt)$`)
	declaration   = regexp.MustCompile(`^(?:(?:pub(?:\(crate\))?|async|public|private|static|export|default|unsafe) )*(?:func|fn|def|type|struct|class|interface|enum|trait|function|const|mod)\b`)
)

// Preserve Zoekt order within each group. Hints work without a syntax index.
func rankText(hits []Hit) (counts [5]int) {
	var groups [5][]Hit
	path, rank := "", 1
	for _, h := range hits {
		if h.Path != path {
			path, rank = h.Path, 1
			switch {
			case docPath.MatchString(path):
				rank = 4
			case generatedPath.MatchString(path):
				rank = 3
			case testPath.MatchString(path):
				rank = 2
			}
		}
		i := rank
		if i == 1 && declaration.MatchString(h.Text) {
			i = 0
		}
		groups[i] = append(groups[i], h)
	}
	for i, group := range groups {
		counts[i] = copy(hits, group)
		hits = hits[counts[i]:]
	}
	return counts
}
