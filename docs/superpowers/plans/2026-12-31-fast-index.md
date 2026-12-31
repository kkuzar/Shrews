# Fast Index Implementation Plan

> **For agentic workers:** use superpowers:executing-plans to implement this plan task by task.

**Goal:** the first index of a large repository takes less than half of the time of v0.4.2, and any graph of Unreal Engine needs at most 1 GB.

**Architecture:** uses go in packed segments (`uses.go`), the words of `find` go in their own database (`words.go`), and the graph works with numbers (`graph.go`). `store.go` keeps one writer for the small tables.

**Tech Stack:** Go, modernc SQLite, no new module.

**Spec:** `docs/superpowers/specs/2026-12-30-fast-index-design.md`

## Global Constraints

- One build or test at a time in the session. As few lines as possible.
- The answers of `refs`, `calls`, `find` and `graph` are the same as in v0.4.2; a script compares them before the old code goes away.
- First index of Unreal Engine: 70 s or less, 3.4 GB or less. Graph: 1 GB or less.

## Review Focus

1. A file changes many times: old uses never come back, and the segments do not grow without a limit (Task 2).
2. A crash between the commits of the two databases (Task 3).
3. An old index: the settings and `-only` stay, the reason is on the screen (Task 3).
4. A file larger than the full queue must not block the index (Task 2).
5. A definition in a file that changes during the question (Task 4).

### Task 1: splitter

`wordsOf(s string) iter.Seq[string]` in `store.go`. Test: random text against the old pattern.

### Task 2: uses in segments

`uses.go`: `use`, `encode`, `decode`, `packer` (`add`, `join`, `end`), `(*Index).uses(ctx, q, name, f)`. Tables `seg(id, n)` and `post(seg, first, data)`; `file.def` is the first definition of a file, `file.uses` the number of its uses; `file.id` is never used twice.
Tests: random data there and back; one name larger than a block; join after more than 100 updates; most uses old.

### Task 3: words in their own database, new format

`words.go`: `wordWriter` (`put`, `remove`, `commit`, `close`), `(*Index).words(ctx)`. `meta.words` has the name of the file and its change number. A lost or wrong file: `apply` reads all files again and keeps the rows of the unchanged ones, so SCIP data stays.
Tests: crash between the databases, deleted file, index of format 1.

### Task 4: graph

`graph.go`: `web` (numbers and `resolve`), `near` for the symbols around a name, `remap` for the stored map (`mapfile`, `link`, `top`, `hop`). `Remap` is public for `r`, `graph -new` and the button of the page.
Tests: each definition alone, all together and the stored map give the same edges, with and without SCIP; the old map stays until `Remap` when it was slow.

### Task 5: compare, measure, document

Compare with v0.4.2 on Shrews with SCIP and on a part of Unreal Engine. Measure first index, updates, questions and graph on Unreal Engine. README and site.
