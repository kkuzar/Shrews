package core

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// LocalConfig holds the choice of the user for one repository. Git does not see it. The team file is ConfigName.
const LocalConfig = dirName + "/config.yaml"

const defaultConfig = `# Shrews: which files of this repository are in the index.
# Patterns have the format of .gitignore. The last pattern that matches decides.
# After a change, run: shrews index. The screen of "shrews tui" changes this file too.

# Only these folders. Empty = all, for example: [src/, docs/]
include: []

exclude:
  - .*/ # folders that start with a dot
  - "!.github/" # but keep the workflows
  # output of other code tools
  - graphify-out/
  - repomix-output.*
  - index.scip
  - cscope.out
  - cscope.*.out
  - GTAGS
  - GRTAGS
  - GPATH
  - TAGS

# Larger files are not in the index: shrews status -skipped
max-size: 2MB
`

// readLocal reads LocalConfig. Without the file, the default is valid.
func (x *Index) readLocal() (Scope, error) {
	b, err := os.ReadFile(filepath.Join(x.full().Root, LocalConfig))
	if os.IsNotExist(err) {
		b, err = []byte(defaultConfig), nil
	}
	if err != nil {
		return Scope{}, err
	}
	var c struct {
		Include, Exclude []string
		MaxSize          string `yaml:"max-size"`
	}
	d := yaml.NewDecoder(bytes.NewReader(b))
	d.KnownFields(true)                                             // a wrong word must not be silent
	if err := d.Decode(&c); err != nil && !errors.Is(err, io.EOF) { // EOF: an empty file
		return Scope{}, fmt.Errorf("%s: %w", LocalConfig, err)
	}
	s := Scope{Include: c.Include, Exclude: c.Exclude, MaxSize: maxFileSize}
	if c.MaxSize != "" {
		if s.MaxSize, err = parseSize(c.MaxSize); err != nil {
			return Scope{}, fmt.Errorf("%s: %w", LocalConfig, err)
		}
	}
	return s, nil
}

// SetFolder puts a folder in the index or leaves it out. It changes only the list `exclude` of LocalConfig.
func (x *Index) SetFolder(dir string, in bool) error {
	file := filepath.Join(x.full().Root, LocalConfig)
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	var doc yaml.Node // it keeps the comments
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return err
	}
	if len(doc.Content) == 0 { // an empty file
		doc = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode}}}
	}
	if doc.Content[0].Kind != yaml.MappingNode {
		return fmt.Errorf("%s has no list `exclude`", LocalConfig)
	}
	var list *yaml.Node
	for i, n := range doc.Content[0].Content {
		if i%2 == 1 && doc.Content[0].Content[i-1].Value == "exclude" {
			list = n
		}
	}
	if list == nil {
		list = &yaml.Node{}
		doc.Content[0].Content = append(doc.Content[0].Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "exclude"}, list)
	}
	if list.Kind != yaml.SequenceNode {
		*list = yaml.Node{Kind: yaml.SequenceNode}
	}
	out := "/" + escapeGlob(dir) + "/"
	list.Content = slices.DeleteFunc(list.Content, func(n *yaml.Node) bool { return n.Value == out || n.Value == "!"+out })
	lines := slices.Clone(builtin)
	for _, n := range list.Content {
		lines = append(lines, n.Value)
	}
	rs, err := compile("", lines)
	if err != nil {
		return err
	}
	if !in || covers(rs, dir+"/x") { // to leave a folder out needs its own line: the team file can include it
		if in {
			out = "!" + out
		}
		list.Content = append(list.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: out})
	}
	var w bytes.Buffer
	e := yaml.NewEncoder(&w)
	e.SetIndent(2)
	if err := firstErr(e.Encode(&doc), e.Close()); err != nil {
		return err
	}
	return os.WriteFile(file, w.Bytes(), 0o644)
}

// Folder is a folder of the repository, also when it is not in the index.
type Folder struct {
	Path  string
	Files int  // with all folders below it
	Out   bool // not in the index
}

// Folders lists the folders that the last update saw, sorted by path.
func (x *Index) Folders() ([]Folder, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	l, err := x.newLister(context.Background())
	if err != nil {
		return nil, err
	}
	sum := map[string]int{}
	for d, n := range x.folders {
		for ; d != "."; d = path.Dir(d) {
			sum[d] += n
		}
	}
	var out []Folder
	for _, d := range slices.Sorted(maps.Keys(sum)) {
		out = append(out, Folder{d, sum[d], l.skipDir(d) != "" || !l.inScope(d+"/x")})
	}
	// "a/b" comes before "a-b", so that a folder and its content are together.
	slices.SortFunc(out, func(a, b Folder) int { return slices.Compare(strings.Split(a.Path, "/"), strings.Split(b.Path, "/")) })
	return out, nil
}

// ignoredText names the folders and files that LocalConfig leaves out, the largest first.
func ignoredText(ignored map[string]int) string {
	names := slices.SortedFunc(maps.Keys(ignored), func(a, b string) int {
		return cmp.Or(ignored[b]-ignored[a], strings.Compare(a, b))
	})
	var s []string
	for i, n := range names {
		if i == 6 {
			s = append(s, fmt.Sprintf("and %d more", len(names)-i))
			break
		}
		if ignored[n] > 1 {
			n += fmt.Sprintf(" (%d files)", ignored[n])
		}
		s = append(s, n)
	}
	return strings.Join(s, ", ")
}
