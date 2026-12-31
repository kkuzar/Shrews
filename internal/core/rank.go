package core

import "regexp"

var (
	docPath       = regexp.MustCompile(`(?i)\.(md|mdx|rst|txt|adoc|html?)$`)
	generatedPath = regexp.MustCompile(`(?i)(^|[/._-])(gen|generated|pb|min)([/._-]|$)`)
	testPath      = regexp.MustCompile(`(?i)(^|[/._-])(tests?|specs?|__tests__)([/._-]|$)|Test\.(java|kt)$`)
	declaration   = regexp.MustCompile(`^(?:(?:pub(?:\(crate\))?|async|public|private|static|export|default|unsafe) )*(?:func|fn|def|type|struct|class|interface|enum|trait|function|const|mod)\b`)
)

// Keep each file together. Within source files, show declarations first.
func rankText(hits []Hit) (counts [5]int) {
	var groups [5][]Hit
	for rest := hits; len(rest) > 0; {
		path := rest[0].Path
		n := 1
		for n < len(rest) && rest[n].Path == path {
			n++
		}
		file := rest[:n]
		rest = rest[n:]
		rank := 1
		switch {
		case docPath.MatchString(path):
			rank = 4
		case generatedPath.MatchString(path):
			rank = 3
		case testPath.MatchString(path):
			rank = 2
		default:
			code := file[:0]
			for _, h := range file {
				if declaration.MatchString(h.Text) {
					groups[0] = append(groups[0], h)
					counts[0]++
					rank = 0
				} else {
					code = append(code, h)
				}
			}
			file = code
		}
		counts[max(rank, 1)] += len(file)
		groups[rank] = append(groups[rank], file...)
	}
	for _, group := range groups {
		hits = hits[copy(hits, group):]
	}
	return counts
}
