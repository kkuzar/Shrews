# Quiet finish and a better report

Status: approved by the owner on 2026-12-30.

## Why

- `shrews` without a command updates the index and then opens a full screen that nobody asked for. The screen updates the index a second time, reads the full graph into memory, and holds it until the user quits. On a very large repository that is many GB, for hours.
- Users of large private repositories want to help, but cannot share names, paths or exact numbers. We need numbers from them to decide what to improve.

## Goals

1. `shrews` prints a short result and ends.
2. People find the graph and the TUI from that result.
3. An answer says when it can be wrong, and a miss names the next command.
4. `shrews report` gives us useful numbers that a company can share.

Not in this work: the new TUI, a limit for memory, correct connections, new languages, faster checks. Each gets its own design.

It would be a failure if a hint reached a pipe, or if a report held a name, a path or an exact count from the repository.

## Approaches

**End of `shrews`:** A. print and end; B. wait for one key; C. print the graph as text. Chosen by the owner: **A**. B costs one more key in each run. C is long and slow on a large repository.

**Report:** A. extend `shrews report`; B. new flags `--benchmark` and `--dump-info`. Chosen by the owner: **A**. The command exists, is local, and is already without names.

## Part 1: quiet finish

### `shrews` on a terminal

First index, or an index with changes:

```
✓ Ready  43 files, 100ms

  Ask      shrews find WORDS
  Explore  shrews tui         graph, source, folders and numbers
  Agents   shrews agents >> CLAUDE.md

! Uses are matched by name. For compiler data: shrews scip
```

Nothing changed:

```
✓ Up to date  43 files, 6ms
  shrews tui · shrews help
```

- The line with `!` shows only when no file has SCIP data.
- Files that are too large or do not parse keep their line, below the first line.
- `shrews index` prints the same first line. In a pipe its output stays as it is today.
- `shrews` in a pipe still prints the help.
- `shrews tui` stays as it is, until the new TUI.

### Progress on a terminal

One line that changes in place, and it goes away at the end. The lines `started` and `done in` stay for logs only. The long list of folders that are left out becomes `left out: N files in M folders, see shrews status`. The full list goes to `shrews status`.

### Removed

- The second update, and the parameter `live` of `runHome` with its branches.
- The question about `.gitignore` (`offerIgnore` and its test). The folder already ignores itself.

### Installed packages stay out

Git decides which files are in the index, so an ignored `node_modules` is already out. Tested with v0.3:

| `node_modules` is | In the index today | New |
| --- | --- | --- |
| ignored by Git | no | no |
| in a folder without Git | no, and the user cannot change it | no, the user can change it |
| committed to Git | **yes** | no, the user can change it |
| new, and not ignored | **yes** | no, the user can change it |

`node_modules/`, `.venv/` and `__pycache__/` become built-in rules that stand before the rules of `.shrews/config.yaml`, and leave `skipDirs`. They also work for a repository that already has this file. `"!node_modules/"` under `exclude` brings the folder back.

What Git ignores stays out, also with this line; `-add` below brings it in. `vendor/` stays in the index, because the name is also used for own code.

Tests: the four rows, each with and without `"!node_modules/"`, and a repository with an old settings file.

### `shrews index -add PATH`

`shrews index -add node_modules/react` keeps the index and adds this folder, also when Git ignores it. There is no command that indexes everything: installed packages can have a million files, and they would hide the user's own code.

- PATH is a folder or a file in the repository, not a pattern. Repeat the flag for more. A path that does not exist, or is outside the repository, is an error.
- Shrews remembers the choice with `-only` and `-exclude`. A later `-add` adds to it. `-all` forgets it.
- Shrews reads the folder itself, as it does without Git. The built-in rules and the `.gitignore` files above PATH do not apply to it; `-exclude`, `max-size` and `.gitignore` files inside PATH do.
- With `-only`, the index has both.
- `-only` that finds 0 files says so, and names `-add` when the path exists.

Tests: an ignored folder, one package of several, a second update that keeps it, `-all`, `-add` with `-only`, a bad path, and a file that is listed two times.

### Honest answers

| Today | New |
| --- | --- |
| `refs Index.Close` lists the uses of every `Close` without a warning | `! 3 definitions have the name Close; the type is not checked. Exact: shrews scip` |
| `show open` finds a test helper and does not mention `Open` | first line: `also: Open internal/core/store.go:108` |
| `show store.go` finds nothing | the outline, when exactly one file has this name; with several, their paths |
| `s` with a regex that does not parse gives only the error | the error, and `write \( for (`; quotes do not help, this was tested |

These lines are part of the answer, so they also go to a pipe: an agent needs them.

After `refs` and `calls`, only when stdout is a terminal, stderr gets `See the graph: shrews graph NAME`. It becomes `shrews tui NAME` with the new TUI. `shrews status` gets the same kind of line.

## Part 2: `shrews report`

### What it prints

```
shrews report v0.4.0. Rounded numbers, no names, no paths. Nothing was sent.

machine     darwin/arm64, 14 cores, 64 GB
repository  10^5 files, 10^6 definitions, 10^7 references
languages   go 10^5, python 10^4, other 10^3
index       database ~20 GB, text ~20 GB, SCIP no
first index list ~7 s, parse ~200 s, save ~100 s, text ~3 s, memory ~3 GB

command  runs   p50     p95     check p95  tokens p50  nothing found  cut
refs     10^2   ~5 ms   ~40 ms  ~7 s       ~100        10%            20%
```

The numbers above are an example.

### Rules for the numbers

- Counts are powers of ten: `10^5`. Below 10 it prints `<10`.
- Times, sizes and tokens have one digit that is not zero: `~7 s`, `~20 GB`.
- Shares are rounded to 10%.
- Languages come from a fixed list in the program. Every other file type counts as `other`, because an unusual extension can be the name of a product.
- Patterns from the settings are never printed, only how many there are.
- Errors are counted. Their text is never printed.

The local log keeps exact numbers, as today. Only the output is rounded. The log gets two new numbers: the time of the save phase, and the peak memory of the process. Windows has no peak memory in the first version.

### `shrews report -bench`

It adds a test with questions that Shrews makes itself. It stops after 60 s and says how many questions it asked.

1. One check for changed files, with its time.
2. 20 functions at equal steps through the index. For each: `show`, `refs`, `calls`, `find` and `s`. It prints p50 and p95 for each command, and the peak memory. The answers and the names go nowhere, and the log does not get these questions.
3. Quality, as shares:
   - names that have more than one definition
   - calls that fit several definitions
   - generated files, from the first 2 KB of 500 files (`DO NOT EDIT`, `@generated`)

Use: `shrews report -bench >> shrews.txt`, read the file, then send it.

`shrews report -delete` and `SHREWS_LOG=off` stay.

## Size

| Part | New lines | Removed lines |
| --- | --- | --- |
| Quiet finish and progress | about 50 | about 60 |
| Honest answers and hints | about 40 | 0 |
| Installed packages | about 5 | about 1 |
| `-add` | about 40 | 0 |
| Report | about 80 | about 30 |
| Bench | about 80 | 0 |

These are estimates, without tests. No new library. The format of the index does not change, so nobody has to index again.

## Tests

- `shrews` on a terminal prints the result, ends, and updates one time. The same command in a pipe prints the help.
- Hints are absent when stdout is not a terminal.
- Each row of the table “Honest answers”, plus a name with one definition, which must not get the warning.
- **Privacy:** index a repository whose folder, file, symbol, extension and settings have the word `SECRET`, run questions, then `report` and `report -bench`. The output must not contain that word, or any count of 10 or more that is not rounded.
- Rounding: 0, 9, 10, 99,999 and 100,000.
- The bench stops at its limit and gives what it has.

`make test`, `make lint` and `make cover`; the coverage must not go down.

## Documents

README and `site/` describe the screen that opens by itself. They change with the release, in English and Chinese. The design proposal stays in the artifact and does not go to `site/`.

## Changed while building

- The result has no number of definitions: to count them takes 14 s on Unreal Engine.
- The two shares about names come from 500 samples each, for the same reason. The first is a share of definitions, not of names.
- `shrews status` names the first 6 folders that are left out, then their number, as before.
- `also:` compares only the case of the first letter, because the index can answer that at once.
- The 60 s of the bench start after the check for changed files.

## My calls, please check

1. The question about `.gitignore` goes away.
2. The report has no type of disk and no size for each table. Both need slow or system-specific code. The time of the check and the number of references tell us nearly the same.
3. The rounding cannot be turned off.
