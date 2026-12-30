# Quiet Finish and Report Implementation Plan

> **For agentic workers:** use superpowers:executing-plans to implement this plan task by task.

**Goal:** `shrews` prints a short result and ends, installed packages stay out unless the user adds them, answers say when they can be wrong, and `shrews report` gives rounded numbers that a company can share.

**Architecture:** `internal/core` holds the rules, the answers and the report. `cmd/shrews` only decides what a terminal shows. No change of the index format.

**Tech Stack:** Go, SQLite, bubbletea; `golang.org/x/sys` (already in go.mod) for the memory numbers.

**Spec:** `docs/superpowers/specs/2026-12-30-quiet-finish-and-report-design.md`

## Global Constraints

- No commit, push or branch change without the word of the owner.
- One build or test at a time in the session.
- As few lines as possible. Coverage does not go below 88.7%.
- A hint never reaches a pipe. A warning about the answer does.
- The report never holds a name, a path, an unknown extension or an exact count from the repository.
- A line that prints after each run must not scan the table `def` or `ref`: a count by kind takes 14 s on Unreal Engine. So the result has the number of files and the time, not the definitions.

## Review Focus

1. A pnpm package is a symbolic link: `-add node_modules/react` must index its files (Task 1).
2. A repository with an old `.shrews/config.yaml` also gets the built-in rules, and the TUI can put `node_modules` back (Task 1).
3. `-add` with a path outside the repository, `.`, or `.git` is an error (Task 1).
4. The other case of a name must not scan the table on a large index (Task 3).
5. `report -bench` without an index gives an error and does not start a long first index (Task 5).

### Task 1: installed packages and `-add`

**Files:** `internal/core/scope.go`, `config.go`, `store.go`; `cmd/shrews/main.go`; tests `config_test.go`, `main_test.go`

**Interfaces:** `Scope.Add []string`; `var builtin = []string{"node_modules/", ".venv/", "__pycache__/"}`; `SetScope` checks the paths of `Add`.

- [ ] Tests: `TestPackages` (ignored, no Git, committed, new; each with and without `"!node_modules/"`; old settings file; `SetFolder`), `TestAdd` (ignored folder, one of two packages, link, second update, `-exclude`, with `Include`, bad paths), command rows for `-add`, `-only` with 0 files and `-all`.
- [ ] Built-in rules stand before `local.Exclude` in `newLister` and `SetFolder`; the three names leave `skipDirs`.
- [ ] `list` walks each path of `Add` with a second lister that has only the lists `out` and `max`, then joins its files.
- [ ] `go test ./internal/core ./cmd/shrews`

### Task 2: quiet finish

**Files:** `cmd/shrews/main.go`, `home.go`; `internal/core/progress.go`, `store.go`; tests `main_test.go`, `home_test.go`, `progress_test.go`

**Interfaces:** `Stats.Out int` (how many folders and files the rules leave out); `(*Index).Exact(ctx) bool`; `finish(st core.Stats, took time.Duration, note string, exact bool) string` in `cmd/shrews`; `var isTerminal func(any) bool`.

- [ ] Tests: on a terminal, `""` prints `✓ Ready`, then `✓ Up to date`, and makes one line `index` in the log for each run; `index` in a pipe is as before; hints only on a terminal.
- [ ] `started`, `done in`, `indexing N files` and the list of left-out folders go to the log only when `Live == nil`. `status` prints the list.
- [ ] Remove `offerIgnore`, the field and parameter `live`, `phaseLine`, and their tests.

### Task 3: honest answers

**Files:** `internal/core/query.go`; test `core_test.go`

- [ ] Tests: each row of the table in the spec; a name with one definition has no `!`.
- [ ] `refs`: count the definitions of the base name. `show`: `otherCase(name string) string` changes the case of the first letter, so the index `def_name` answers. `show FILE`: compare the end of the path, only when no definition matches.

### Task 4: `shrews report`

**Files:** `internal/core/report.go`, `mem_darwin.go`, `mem_linux.go`, `mem_other.go`, `store.go`; test `report_test.go`

**Interfaces:** `count(n int) string`, `about(n float64, unit string) string`, `peakMemory() int64`, `totalMemory() int64` (bytes, 0 = not known); `event.Save`, `event.Mem` (MB).

- [ ] Tests: rounding of 0, 9, 10, 99,999, 100,000; the privacy test with the word in each place, and no number of 10 or more that is not rounded.

### Task 5: `shrews report -bench`

**Files:** `internal/core/bench.go`, `cmd/shrews/main.go`; test `report_test.go`

**Interfaces:** `(*Index).Bench(ctx context.Context, w io.Writer, limit time.Duration) error`

- [ ] Tests: all five commands show, the log gets no question, a limit of 0 stops at once with a note, no index gives an error, the privacy test.

### Task 6: documents and checks

- [ ] README, help text. `site/` waits for the release.
- [ ] `make lint`, `make race`, `make cover`, builds for Windows and Linux, a run on this repository and on Unreal Engine.
