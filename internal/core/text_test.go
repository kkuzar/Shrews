package core

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestBroadSearch(t *testing.T) {
	x := empty(t)
	text := "ab c\n\n\tx\n  \n" + strings.Repeat("é", 300) + "\nlast"
	write(t, x.Root, "a.txt", text)
	write(t, x.Root, "b.txt", "") // no line
	x, err := Open(x.Root)
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	update(t, x, true)
	for _, c := range []struct {
		q    string
		want []int
	}{
		{".", []int{1, 3, 4, 5, 6}},
		{`\w`, []int{1, 3, 6}},
		{`\s`, []int{1, 3, 4, 5}}, // the end of a line is a space too; Zoekt does not report empty lines
		{`[^a-z]`, []int{1, 3, 4, 5}},
		{`[ab] lang:nothing`, nil},
		{"a", []int{1, 6}},
	} {
		hits, partial, err := x.Text(context.Background(), "file:a.txt "+c.q)
		var got []int
		for _, h := range hits {
			if h.Line > 0 {
				got = append(got, h.Line)
			}
		}
		slices.Sort(got)
		if err != nil || partial || fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("%s: lines %v, want %v; partial %v, %v", c.q, got, c.want, partial, err)
		}
	}
	defer func(d time.Duration) { textLimit = d }(textLimit)
	textLimit = 0
	var b strings.Builder
	if err := x.Run(context.Background(), &b, []string{"s", "."}); err != nil {
		t.Fatal(err)
	}
	has(t, b.String(), "the answer is not complete")
}
