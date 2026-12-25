package main

import (
	"fmt"
	"path"
	"strings"

	"github.com/kkuzar/Shrews/internal/core"
)

// folders is the page of `shrews tui` that puts folders in the index or leaves them out.
type folders struct {
	all     []core.Folder // sorted, so that the content of a folder comes after it
	open    map[string]bool
	at      int // the selected row
	changed bool
}

// rows are the folders whose parents are all open.
func (f folders) rows() []core.Folder {
	var out []core.Folder
	shown := map[string]bool{".": true}
	for _, d := range f.all {
		if shown[path.Dir(d.Path)] {
			out = append(out, d)
			shown[d.Path] = f.open[d.Path]
		}
	}
	return out
}

// key handles a key. It returns a note for the user.
func (f *folders) key(x *core.Index, key string) string {
	rows := f.rows()
	if len(rows) == 0 {
		return ""
	}
	f.at = min(f.at, len(rows)-1)
	d := rows[f.at]
	switch key {
	case "up", "k":
		f.at = max(0, f.at-1)
	case "down", "j":
		f.at = min(len(rows)-1, f.at+1)
	case "right", "enter", "l":
		f.open[d.Path] = key != "enter" || !f.open[d.Path]
	case "left", "h":
		f.open[d.Path] = false
	case "space":
		if err := x.SetFolder(d.Path, d.Out); err != nil {
			return "error: " + err.Error()
		}
		all, err := x.Folders()
		if err != nil {
			return "error: " + err.Error()
		}
		f.all, f.changed = all, true
		if f.rows()[f.at].Out == d.Out {
			return "no change: a folder above it, " + core.ConfigName + " or a flag decides"
		}
	}
	if f.changed {
		return "press r to update the index"
	}
	return ""
}

func (f folders) view(height int) string {
	rows := f.rows()
	if len(rows) == 0 {
		return "no folders"
	}
	var b strings.Builder
	b.WriteString("✓ in the index   ✗ not in the index   (" + core.LocalConfig + ")\n\n")
	height = max(1, height-2)
	from := max(0, min(f.at-height/2, len(rows)-height))
	for i := from; i < min(len(rows), from+height); i++ {
		d, cursor, mark, fold := rows[i], " ", "✓", "▸"
		if i == f.at {
			cursor = "›"
		}
		if d.Out {
			mark = "✗"
		}
		if f.open[d.Path] {
			fold = "▾"
		}
		files := ""
		if d.Files > 0 {
			files = fmt.Sprintf("  %d files", d.Files)
		}
		fmt.Fprintf(&b, "%s %s %s%s %s%s\n", cursor, mark, strings.Repeat("  ", strings.Count(d.Path, "/")), fold, path.Base(d.Path), files)
	}
	return b.String()
}
