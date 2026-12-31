package core

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

const (
	liveEvery  = 200 * time.Millisecond // a terminal line
	saveEvery  = time.Second            // the file for `shrews status`
	logEvery   = 10 * time.Second       // a line in a log
	rateWindow = 30 * time.Second
	etaAfter   = 5 * time.Second // before this, the rate says little
)

// Phases of an update. An update leaves out the phases that have no work.
var Phases = [...]string{"list", "parse", "save", "text", "text save"}

const (
	phaseList = iota
	phaseParse
	phaseSave
	phaseText
	phaseTextSave
)

// State is one moment of an update. The process that holds the lock writes it to a file for `shrews status`.
type State struct {
	PID         int
	N           int    // 1 = the first of Phases, 0 = nothing runs
	Phase       string // [1/5] list
	Done, Total int64  // Total = 0: not known, or no files
	Rate        float64
	Start, Now  time.Time
}

func (s State) String() string {
	d := s.Now.Sub(s.Start)
	if s.Total == 0 {
		return s.Phase + ": " + clock(d)
	}
	t := fmt.Sprintf("%s: %d/%d files (%d%%), %.0f files/s, %s", s.Phase, s.Done, s.Total, s.Done*100/s.Total, s.Rate, clock(d))
	if d >= etaAfter && s.Rate > 0 && s.Done < s.Total {
		t += ", ETA " + clock(time.Duration(float64(s.Total-s.Done)/s.Rate*float64(time.Second)))
	}
	return t
}

// clock prints 45s, 12m04s or 1h02m03s.
func clock(d time.Duration) string {
	s := int(d.Seconds())
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm%02ds", s/60, s%60)
	}
	return fmt.Sprintf("%dh%02dm%02ds", s/3600, s/60%60, s%60)
}

type sample struct {
	at   time.Time
	done int64
}

// progress reports an update. Workers only add to done; one goroutine does the rest.
type progress struct {
	x      *Index
	done   atomic.Int64
	quit   chan struct{}
	wg     sync.WaitGroup
	mu     sync.Mutex // for the fields below
	quiet  bool       // only write the file
	now    State
	recent []sample // one for each second of rateWindow
	logged time.Time
}

// startProgress needs the lock of the index, so there is one writer of the file.
func (x *Index) startProgress(quiet bool) *progress {
	p := &progress{x: x, quiet: quiet, quit: make(chan struct{})}
	p.wg.Go(func() {
		t := time.NewTicker(liveEvery)
		defer t.Stop()
		for {
			select {
			case <-p.quit:
				return
			case <-t.C:
				p.tick()
			}
		}
	})
	return p
}

// begin ends the phase before and starts the next one.
func (p *progress) begin(phase, total int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.end()
	t := time.Now()
	p.done.Store(0)
	p.now = State{PID: os.Getpid(), N: phase + 1, Phase: fmt.Sprintf("[%d/%d] %s", phase+1, len(Phases), Phases[phase]), Total: int64(total), Start: t, Now: t}
	p.recent, p.logged = []sample{{t, 0}}, t
	p.save()
	switch {
	case p.quiet:
	case p.x.Live != nil:
		p.x.Live(p.now)
	default:
		p.x.Log("%s: started", p.now.Phase)
	}
}

func (p *progress) end() {
	if !p.quiet && p.x.Live == nil && p.now.Phase != "" {
		p.x.Log("%s: done in %s", p.now.Phase, clock(time.Since(p.now.Start)))
	}
}

// stop comes before the lock is free.
func (p *progress) stop(err error) {
	close(p.quit)
	p.wg.Wait()
	if err == nil {
		p.end()
	}
	if p.x.Live != nil {
		p.x.Live(State{})
	}
	if file := p.x.progressFile(); os.Remove(file) != nil { // on Windows, while another process reads it
		_ = os.WriteFile(file, []byte("{}"), 0o644)
	}
}

func (p *progress) tick() {
	p.mu.Lock()
	defer p.mu.Unlock()
	t, first := time.Now(), p.recent[0]
	p.now.Now, p.now.Done = t, p.done.Load()
	if d := t.Sub(first.at).Seconds(); d > 0 {
		p.now.Rate = float64(p.now.Done-first.done) / d
	}
	if t.Sub(p.recent[len(p.recent)-1].at) >= saveEvery {
		p.save()
		if p.recent = append(p.recent, sample{t, p.now.Done}); t.Sub(first.at) >= rateWindow {
			p.recent = p.recent[1:]
		}
	}
	switch {
	case p.quiet:
	case p.x.Live != nil:
		p.x.Live(p.now)
	case t.Sub(p.logged) >= logEvery:
		p.logged = t
		p.x.Log("%s", p.now)
	}
}

func (x *Index) progressFile() string { return filepath.Join(x.dir, "progress.json") }

// save replaces the file in one step. Without the file, only `shrews status` knows less.
func (p *progress) save() {
	b, _ := json.Marshal(p.now)
	file := p.x.progressFile()
	if os.WriteFile(file+".tmp", b, 0o644) == nil {
		_ = os.Rename(file+".tmp", file)
	}
}

// Running tells what another process does with the index, or where it died. It never waits for the lock.
func (x *Index) Running(ctx context.Context) string {
	x = x.full()
	b, err := os.ReadFile(x.progressFile())
	var s State
	if err != nil || json.Unmarshal(b, &s) != nil || s.N == 0 {
		return ""
	}
	ago := clock(time.Since(s.Now))
	unlock, err := x.lock(ctx, false)
	if err != nil {
		return fmt.Sprintf("index running (process %d): %s; last update %s ago\n", s.PID, s, ago)
	}
	defer unlock()
	if !fileExists(x.progressFile()) { // it ended a moment ago
		return ""
	}
	return fmt.Sprintf("the index process %d died in %s; last update %s ago. Run `shrews index` again\n", s.PID, s, ago)
}
