package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"text/tabwriter"
	"time"
)

const (
	benchNames  = 20  // functions, each with 5 questions
	benchSample = 500 // rows for each share
)

var generated = regexp.MustCompile("DO NOT EDIT|@generated")

// Bench measures questions that it makes from the index. It prints no name and no answer, and the log does not get the questions.
func (x *Index) Bench(ctx context.Context, w io.Writer, limit time.Duration) error {
	x = x.full() // the numbers of a layer have a gap
	var files, defs, posts int
	if err := x.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM file),(SELECT coalesce(max(id),0) FROM def),(SELECT coalesce(max(rowid),0) FROM post)`).Scan(&files, &defs, &posts); err != nil {
		return err
	}
	if files == 0 {
		return errors.New("no index to measure; run `shrews index` first")
	}
	t := time.Now()
	if _, err := x.Update(ctx, false); err != nil {
		return err
	}
	fmt.Fprintf(w, "\nbench\ncheck for changed files %s\n", aboutTime(time.Since(t).Milliseconds()))
	limited, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	// every reads n rows at equal steps through a table with the last id `last`. The query gets the id.
	every := func(n, last int, query string, do func(string)) {
		for i := range n {
			var s string
			if limited.Err() == nil && x.db.QueryRowContext(limited, query, i*last/n+1).Scan(&s) == nil {
				do(s)
			}
		}
	}
	cmds, took, asked := []string{"show", "refs", "calls", "find", "s"}, map[string][]int64{}, 0
	every(benchNames, defs, "SELECT name FROM def WHERE id>=? AND kind IN ('function','method') ORDER BY id LIMIT 1", func(name string) {
		for _, c := range cmds {
			q := name
			if c == "s" {
				q = regexp.QuoteMeta(name)
			}
			t := time.Now()
			_ = x.run(limited, &meter{Writer: io.Discard}, []string{c, "--", q})
			if limited.Err() == nil { // a question that the limit stopped has no time
				took[c], asked = append(took[c], time.Since(t).Milliseconds()), asked+1
			}
		}
	})
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "command\tp50\tp95\t")
	for _, c := range cmds {
		if v := took[c]; len(v) > 0 {
			fmt.Fprintf(tw, "%s\t%s\t%s\t\n", c, aboutTime(percentile(v, 50)), aboutTime(percentile(v, 95)))
		}
	}
	if err := tw.Flush(); err != nil {
		return err
	}

	// How often a name alone cannot decide, and how much of the code no person wrote.
	several := func(all, more *int) func(string) {
		return func(name string) {
			n := 0
			if x.db.QueryRowContext(limited, "SELECT count(*) FROM (SELECT 1 FROM def WHERE name=? LIMIT 2)", name).Scan(&n) == nil && n > 0 {
				*all++
				*more += n - 1
			}
		}
	}
	var d, dMore, c, cMore, f, fMore int
	every(benchSample, defs, "SELECT name FROM def WHERE id>=? AND kind<>'file' ORDER BY id LIMIT 1", several(&d, &dMore))
	at := 0
	every(benchSample, posts, "SELECT data FROM post WHERE rowid>=? ORDER BY rowid LIMIT 1", func(b string) {
		var calls []string
		decode([]byte(b), "", func(u use) {
			if u.call {
				calls = append(calls, u.name)
			}
		})
		if at++; len(calls) > 0 {
			several(&c, &cMore)(calls[at*7919%len(calls)]) // a prime, so that a block with many samples gives different calls
		}
	})
	every(benchSample, files, "SELECT path FROM file WHERE id>=(SELECT min(id) FROM file)+?-1 ORDER BY id LIMIT 1", func(p string) {
		if h, err := os.Open(x.path(p)); err == nil {
			b, _ := io.ReadAll(io.LimitReader(h, 2<<10))
			_ = h.Close()
			f++
			if generated.Match(bytes.ToUpper(b)) || generated.Match(b) {
				fMore++
			}
		}
	})
	fmt.Fprintf(w, "definitions that share their name %s\ncalls that fit several definitions %s\ngenerated files %s\nmemory %s\n",
		tenths(dMore, d), tenths(cMore, c), tenths(fMore, f), aboutBytes(peakMemory()))
	if limited.Err() != nil && ctx.Err() == nil {
		fmt.Fprintf(w, "stopped at the limit of %s after %d of %d questions\n", limit, asked, benchNames*len(cmds))
	}
	return ctx.Err()
}
