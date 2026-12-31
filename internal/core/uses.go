package core

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/binary"
	"slices"
	"strings"
	"sync"
)

// use says that a definition uses a name. def is the place of the definition in its file + 1, 0 = file scope.
type use struct {
	name string
	file int64
	def  int
	call bool
	at   []byte // see packLines
}

// packLines keeps the difference to the line before. The lines go up, so most of them need one byte.
func packLines(lines []int) (b []byte) {
	last := 0
	for _, l := range lines {
		b = binary.AppendUvarint(b, uint64(l-last))
		last = l
	}
	return b
}

func (u *use) lines() (out []int) {
	for b, l := u.at, 0; len(b) > 0; out = append(out, l) {
		l += int(next(&b))
	}
	return out
}

// n is the number of lines: each number has one last byte.
func (u *use) n() (n int) {
	for _, c := range u.at {
		if c < 0x80 {
			n++
		}
	}
	return n
}

func next(b *[]byte) uint64 {
	v, n := binary.Uvarint(*b)
	*b = (*b)[n:]
	return v
}

func nextBytes(b *[]byte) []byte {
	n := next(b)
	v := (*b)[:n:n]
	*b = (*b)[n:]
	return v
}

func appendBytes[T string | []byte](b []byte, v T) []byte {
	return append(binary.AppendUvarint(b, uint64(len(v))), v...)
}

// A segment holds the uses of some files, in the order of the names. It never changes: a new version of a file goes
// to a new segment, and the file gets a new number, so nobody finds the old uses. A block is a part of a segment.
const (
	segmentUses = 1 << 19
	blockSize   = 16 << 10
	maxSmall    = 100 // small segments, before join makes one of them
)

type block struct {
	first string // its first name
	data  []byte
}

type segment struct {
	n      int
	blocks []block
}

func encode(us []use) segment {
	slices.SortFunc(us, func(a, b use) int { return cmp.Or(strings.Compare(a.name, b.name), cmp.Compare(a.file, b.file)) })
	s := segment{n: len(us)}
	var b, e []byte
	first := ""
	for i := 0; i < len(us); {
		name, file := us[i].name, int64(0)
		for e = e[:0]; i < len(us) && us[i].name == name; i++ {
			u := &us[i]
			k := uint64(u.def) << 1
			if u.call {
				k |= 1
			}
			e = appendBytes(binary.AppendUvarint(binary.AppendUvarint(e, uint64(u.file-file)), k), u.at)
			file = u.file
		}
		if len(b) == 0 {
			first = name
		}
		if b = appendBytes(appendBytes(b, name), e); len(b) >= blockSize || i == len(us) {
			s.blocks = append(s.blocks, block{first, b})
			b = nil
		}
	}
	return s
}

// decode calls f for each use in a block, or only for those of one name. The lines are a part of b.
func decode(b []byte, only string, f func(use)) {
	for len(b) > 0 {
		name, e := nextBytes(&b), nextBytes(&b)
		if only != "" && string(name) != only {
			continue
		}
		u := use{name: string(name)}
		for len(e) > 0 {
			u.file += int64(next(&e))
			k := next(&e)
			u.def, u.call, u.at = int(k>>1), k&1 == 1, nextBytes(&e)
			f(u)
		}
	}
}

// uses calls f for each use of a name. Some are in old versions of files: those files are not in the table `file`.
func (x *Index) uses(ctx context.Context, q querier, name string, f func(use)) error {
	return x.blocks(ctx, q, func(_ int64, b []byte) error { decode(b, name, f); return nil }, `SELECT s.id, p.data FROM IN.seg s
		JOIN IN.post p ON p.rowid=(SELECT rowid FROM IN.post WHERE seg=s.id AND first<=? ORDER BY first DESC LIMIT 1)`, name)
}

// blocks reads the segments of x, and those of the full index below it.
func (x *Index) blocks(ctx context.Context, q querier, f func(seg int64, b []byte) error, query string, a ...any) error {
	for _, in := range []string{"main.", "base."}[:len(x.parts())] {
		if err := blocks(ctx, q, f, strings.ReplaceAll(query, "IN.", in), a...); err != nil {
			return err
		}
	}
	return nil
}

func blocks(ctx context.Context, q querier, f func(seg int64, b []byte) error, query string, a ...any) error {
	rows, err := q.QueryContext(ctx, query, a...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var seg int64
		var b []byte
		if err := firstErr(rows.Scan(&seg, &b)); err != nil {
			return err
		}
		if err := f(seg, b); err != nil {
			return err
		}
	}
	return rows.Err()
}

// sink gives values to f in a goroutine. After an error, f gets no more. end waits for f and can be called again.
func sink[T any](size int, f func(T) error) (put func(T), end func() error) {
	in, done := make(chan T, size), make(chan error, 1)
	go func() {
		var err error
		for v := range in {
			if err == nil {
				err = f(v)
			}
		}
		done <- err
	}()
	return func(v T) { in <- v }, sync.OnceValue(func() error { close(in); return <-done })
}

// packer writes segments. Several goroutines sort and pack; one writes.
type packer struct {
	tx    *sql.Tx
	us    []use
	slots chan struct{}
	put   func(chan segment)
	end   func() error
}

func newPacker(tx *sql.Tx) (*packer, error) {
	seg, err := tx.Prepare("INSERT INTO seg(n) VALUES(?)")
	if err != nil {
		return nil, err
	}
	post, err := tx.Prepare("INSERT INTO post VALUES(?,?,?)")
	if err != nil {
		return nil, err
	}
	p := &packer{tx: tx, slots: make(chan struct{}, 4)}
	p.put, p.end = sink(cap(p.slots), func(c chan segment) error {
		s := <-c
		r, err := seg.Exec(s.n)
		if err != nil {
			return err
		}
		id, _ := r.LastInsertId()
		for _, b := range s.blocks {
			if _, err := post.Exec(id, b.first, b.data); err != nil {
				return err
			}
		}
		return nil
	})
	return p, nil
}

func (p *packer) add(us []use) {
	if p.us = append(p.us, us...); len(p.us) >= segmentUses {
		p.flush()
	}
}

func (p *packer) flush() {
	if len(p.us) == 0 {
		return
	}
	c, us := make(chan segment, 1), p.us
	p.us = make([]use, 0, min(len(us), segmentUses*5/4))
	p.slots <- struct{}{}
	go func() { c <- encode(us); <-p.slots }()
	p.put(c)
}

// join makes one segment from many small ones. When most uses are old, it writes all segments again.
func (p *packer) join() error {
	var small, all, live int
	if err := p.tx.QueryRow("SELECT count(*) FILTER (WHERE n<?), coalesce(sum(n),0), (SELECT coalesce(sum(uses),0) FROM file) FROM seg", segmentUses/2).
		Scan(&small, &all, &live); err != nil {
		return err
	}
	limit := segmentUses / 2
	if all > 2*live+segmentUses {
		limit = all + 1
	} else if small <= maxSmall {
		return nil
	}
	segs, err := ids(p.tx, "SELECT id FROM seg WHERE n<?", limit)
	if err != nil {
		return err
	}
	files, err := ids(p.tx, "SELECT id FROM file ORDER BY id")
	if err != nil {
		return err
	}
	for _, s := range segs {
		var us []use
		if err := blocks(context.Background(), p.tx, func(_ int64, b []byte) error {
			decode(b, "", func(u use) {
				if _, ok := slices.BinarySearch(files, u.file); ok {
					us = append(us, u)
				}
			})
			return nil
		}, "SELECT seg, data FROM post WHERE seg=?", s); err != nil {
			return err
		}
		p.add(us)
		if _, err := p.tx.Exec("DELETE FROM post WHERE seg=?1; DELETE FROM seg WHERE id=?1", s); err != nil {
			return err
		}
	}
	return nil
}

func ids(tx *sql.Tx, q string, a ...any) (out []int64, err error) {
	rows, err := tx.Query(q, a...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
