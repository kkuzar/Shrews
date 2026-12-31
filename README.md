<p align="center"><img src="site/logo.png" width="320" alt="The Shrews logo: a shrew with a backpack full of code files and a green magnifying glass"></p>

# Shrews

[![CI](https://github.com/kkuzar/Shrews/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/kkuzar/Shrews/actions/workflows/ci.yml)
[![Release build](https://github.com/kkuzar/Shrews/actions/workflows/release.yml/badge.svg)](https://github.com/kkuzar/Shrews/actions/workflows/release.yml)
[![Pages](https://github.com/kkuzar/Shrews/actions/workflows/pages.yml/badge.svg?branch=main)](https://kkuzar.github.io/Shrews/)
[![Latest release](https://img.shields.io/github/v/release/kkuzar/Shrews)](https://github.com/kkuzar/Shrews/releases/latest)
[![Downloads](https://img.shields.io/github/downloads/kkuzar/Shrews/total)](https://github.com/kkuzar/Shrews/releases)
[![Go version](https://img.shields.io/github/go-mod/go-version/kkuzar/Shrews)](go.mod)
[![Licence](https://img.shields.io/github/license/kkuzar/Shrews)](LICENSE)

Small, exact answers about code, for AI coding agents and for people.

Shrews is one Go program. It joins four proven parts and gives them one set of questions:

| Part | Work |
| --- | --- |
| [Zoekt](https://github.com/sourcegraph/zoekt) | text and regex search |
| [tree-sitter](https://github.com/odvcencio/gotreesitter) (pure Go port) | definitions, uses and calls in 19 languages, and assembly by line rules |
| [SCIP](https://github.com/scip-code/scip) | compiler-exact references, when an indexer is installed |
| BM25 (SQLite FTS5) | search by words when you do not know the name |

There is no server to run, no C compiler, no Python, no cloud and no embeddings model. The page with the measurements and all tutorials, with recorded screens, in English and Chinese: <https://kkuzar.github.io/Shrews/>

## Install

With Homebrew, on macOS and Linux:

```sh
brew tap kkuzar/shrews https://github.com/kkuzar/Shrews
brew install --cask kkuzar/shrews/shrews
```

Without Homebrew, on macOS and Linux:

```sh
curl -fsSL https://raw.githubusercontent.com/kkuzar/Shrews/main/install.sh | sh
```

The script gets the release for your system, compares the checksum, and puts `shrews` in `~/.local/bin`. Set `SHREWS_BIN` for a different folder and `SHREWS_VERSION` for a different version.

With Go 1.26 or later:

```sh
go install -tags gotreesitter_no_copyleft github.com/kkuzar/Shrews/cmd/shrews@latest
```

Windows: get the zip from [Releases](https://github.com/kkuzar/Shrews/releases).

## Use

```sh
cd your-repo
shrews                        # make or update the index
shrews tui                    # the same on a screen, with all numbers, the graph and the folders
shrews find parse config file # I do not know the name
shrews show Store.Open Close  # the source of one or more definitions
shrews refs Open              # who uses it, and in which function
shrews calls Open             # what it calls, and who calls it
shrews s 'func.*Open lang:go' # text or regex search
shrews graph                  # the relationship view in your browser
shrews merge                  # what a merge of the base branch breaks
```

`shrews` without a command needs a terminal. In a script, use `shrews index`. It prints a short result and ends; `shrews tui` opens the screen.

`shrews s 'struct Alpha|trait Beta'` keeps spaces in the regex. If nothing matches, Shrews tries the terms separately in the same file. An invalid regex such as `fn new(` becomes literal text. Shrews reports either fallback. Use double quotes inside the query for an exact phrase.

CLI exit codes are `0` for success, `1` for no match and `2` for an error. For several names, one match is enough for success. For example, `shrews show Parser || rg Parser` also runs the fallback on a miss.

When a bare name has more than five definitions, `show`, `refs` and `calls` start with a short count by file. Choose a type or file with `Store.Open` or `store.go:Open`, or add `-n N` for results across definitions.

For a narrow text search, try `shrews s 'pub fn open file:^src/'`. Simple positive file filters can read the current files directly (up to 500 files and 24 MiB). Broader queries, shared worktrees and other branches use the normal refresh.

Large initial builds save parsed files in batches of 8,192. If the caller stops, repeat the command. Shrews checks saved files for changes before continuing and publishes text shards together. Use `shrews status` to see progress.

### The screen: `shrews tui`

[See each page as a recording.](https://kkuzar.github.io/Shrews/docs.html#tutorials)

1. Run `shrews tui` in your repository. It shows each phase of the index with a bar, the speed and the time left.
2. The page **Index** opens when the index is ready. `✓` = ready, `✗` = left out, `!` = needs your attention. Below are the numbers of the repository.
3. `tab` goes to the page **Graph**: each folder, how many uses go to it, and the folders that it uses.
4. `tab` goes to the page **Folders**. `→` opens a folder, `←` closes it, and space puts it in the index or leaves it out. Then `r` updates the index.
5. After an edit, `r` updates the index. Before a question this is not necessary.
6. `g` opens the full graph in your browser, and `q` quits.

| Key | Work |
| --- | --- |
| `tab` | next page |
| `↑` `↓` | scroll, or select a folder |
| `→` `←` | open or close a folder |
| space | put the folder in the index, or leave it out |
| `r` | update the index |
| `g` | the graph in the browser |
| `q` | quit |

### Progress

`shrews index` prints its progress on stderr. On a terminal, one line changes in place and goes away at the end. In a log, there is a new line each 10 seconds:

```
shrews: [2/5] parse: started
shrews: [2/5] parse: 210000/522482 files (40%), 720 files/s, 4m51s, ETA 7m13s
shrews: [2/5] parse: done in 12m04s
```

| Phase | Work |
| --- | --- |
| 1 list | find the files and compare them with the index |
| 2 parse | parse the changed files and store the symbols |
| 3 save | build the database indexes and commit; the total is not known |
| 4 text | read all files for the text index; a first index does this in phase 2 |
| 5 text save | write the last text shards and commit; the total is not known |

A phase without work does not show. The ETA is for one phase only, from the rate of the last 30 seconds.

`shrews status` in a second terminal shows the progress of an index that runs, or tells that its process died. It does not wait.

A real answer:

```
$ shrews refs openDB
def internal/core/store.go:133-140 func openDB(file string, pragmas ...string) (*sql.DB, error)
2 uses in 1 files [exact]
internal/core/store.go
  in Open
    124 if x.db, err = openDB(filepath.Join(dir, "index.db"), "busy_timeout(60000)", ...
  in Index.lock
    180 db, err := openDB(filepath.Join(x.Root, dirName, "lock.db"), timeout)
```

The index is in `.shrews/`. That folder ignores itself in Git. Before each answer, Shrews reads the changed files again, so an answer is never older than your last save.

`shrews clean` deletes the index, the graph data, the SCIP data and the local log of the repository. It keeps your settings in `.shrews/config.yaml`, it does not touch your source code, and it stops if another process updates the index. The next question or `shrews index` makes a new index.

### Other branches and merges

`shrews index` also indexes the branches that you will probably merge with:

| You are on | Indexes |
| --- | --- |
| `main` or `master` | 1: your files |
| a branch of `main` | 2: your files, `main` |
| a branch of a different branch | 3: your files, the base branch, `main` |

The index of another branch holds only the files that differ from yours, so it is small. After a new commit, only the files that changed are read again.

```sh
shrews show Store.Open -in main   # the source on main; also for s, find, refs, calls and graph
shrews merge                      # what a merge of the base branch breaks
shrews merge origin/release       # the same for a different branch
```

```
$ shrews merge
merge main into the current branch: 1 commits, 2 files changed there, 3 here, since 53f8888714
files with a text conflict: 1 (only committed changes)
  price.go
changed on both sides: 1
  price.go:3 Price | there: func Price(n int) int -> func Price(n, tax int) int
changed there, used in files that you changed [syntax]: 1
  price.go:3 Price: func Price(n int) int -> func Price(n, tax int) int
    used at login.go:3 price.go:5
changed here, used in files that they changed [syntax]: 1
  mail.go:3 Send: func Send(to string) -> func Send(to, subject string)
    used at order.go:3
```

Git finds only the conflict in `price.go`. Shrews also finds `login.go` and `order.go`, which merge without a conflict and then do not compile.

- Git does not store the base branch. Shrews takes the branch that lacks the fewest commits of yours; this needs Git 2.41. If it is wrong, set it: `git config branch.NAME.gh-merge-base BASE`.
- Shrews reads only what your last `git fetch` got. It uses no network and does not change your repository.
- Answers about another branch are `[exact]` only for the files that are the same on both.
- If more than 20,000 files differ, `shrews index` does not index the branch. The first question with `-in` does it.

### All local branches, and worktrees

```sh
shrews index -branches         # in the main folder of the repository; the choice stays
shrews index -branches=false   # the end of it
```

`-branches` does two things:

- `shrews index` also indexes each local branch that is not merged into `main`: only the files that differ. After a squash merge, Git does not know that a branch is merged; delete that branch.
- Each `git worktree` uses the index of the main folder. Shrews adds only the files that differ there, also those that are not committed. All questions, the graph and the screen work as usual, and the worktree gets no `.shrews/` folder.

An example with 31,678 files (417 MB) and a worktree in which 1,000 files differ:

| | Space | First question |
| --- | --- | --- |
| an index of its own | 1.2 GB | 12 s |
| the shared index | 43 MB | 1.2 s |

- A question in a worktree also looks for changes in the main folder, so it takes about two times as long: 0.6 s and not 0.3 s in this example.
- A worktree that already has an index keeps it. To share, run `shrews clean` in the worktree.
- `shrews scip`, `-only`, `-exclude` and `-add` are for the main folder, and are valid for all its worktrees. The page Folders of `shrews tui` works in a worktree, and also changes the setting for all of them.
- `shrews clean` in the main folder also ends the choice.
- A bare repository has no main folder, so its worktrees cannot share. The same is true for a submodule and for a repository with a separate Git folder.

### How far to trust an answer

| Label | Meaning |
| --- | --- |
| `[exact]` | compiler data from SCIP |
| `[syntax]` | the same name in the syntax tree; it can be a different symbol |
| `[text]` | a text match only |

If a name has several definitions and Shrews cannot decide, it says so. It does not guess.

### Exact answers

Install the indexer for your language, then run `shrews scip`. It starts each installed indexer that fits the repository.

| Language | Indexer |
| --- | --- |
| Go | `go install github.com/scip-code/scip-go/cmd/scip-go@latest` |
| TypeScript | `npm install -g @sourcegraph/scip-typescript` |
| Python | `npm install -g @sourcegraph/scip-python` |
| Rust | `rustup component add rust-analyzer` |
| C, C++ | [scip-clang](https://github.com/sourcegraph/scip-clang/releases), needs `compile_commands.json` |

You can also import a file: `shrews scip index.scip`.

## Choose what is in the index

Shrews does not index what `.gitignore` ignores, also in folders without Git. It also leaves out `node_modules/`, `.venv/` and `__pycache__/`. To read one package, add it: `shrews index -add node_modules/react`.

For yourself, with flags. The choice stays until you change it:

```sh
shrews index src lib                  # only these folders
shrews index -only 'pkg/**/*.go'      # only this pattern
shrews index -exclude third_party -exclude '*.pb.go'
shrews index -add node_modules/react   # also this folder, when Git ignores it
shrews index -all                     # all files again
```

For you only, in `.shrews/config.yaml`. The first run writes this file, and Git does not see it:

```yaml
include: []        # only these folders; empty = all
exclude:
  - .*/            # folders that start with a dot
  - "!.github/"    # but keep the workflows
  - graphify-out/  # output of other code tools
max-size: 2MB
```

The patterns have the format of `.gitignore`, and the last pattern that matches decides. `shrews status` names the folders that are left out. `"!node_modules/"` in the list `exclude` brings back a folder that only Shrews leaves out, not Git. `shrews index -only .vscode` puts such a folder in the index. The page Folders of `shrews tui` changes the file for you: space puts a folder in or leaves it out, then `r` updates the index.

For the full team, in a `.shrewsrc` file in the root of the repository:

```
# patterns have the format of .gitignore
include src/
include docs/
exclude *.gen.go
max-size 5MB
```

Without `max-size`, the limit is 2 MB. `shrews status -skipped` lists the files that are larger.

| Key of `config.yaml` | Type | Without it |
| --- | --- | --- |
| `include` | list of patterns | all files |
| `exclude` | list of patterns; `!` brings something back | only installed packages are left out |
| `max-size` | a number of MB, such as `5MB` or `0.5` | 2MB |

An unknown key is an error. `max-size` in `.shrewsrc` is stronger than in `config.yaml`. The [reference](https://kkuzar.github.io/Shrews/docs.html#reference) has all rules, the files in `.shrews/`, and the formats of `graph -json` and MCP.

A file must pass the flags, `.shrewsrc` and `.shrews/config.yaml`. While the index is partial, `shrews status` and each empty answer say so.

## Connect an agent

Claude Code and Codex. This adds short instructions for all repositories. Run it again after an update of Shrews: it replaces only its own section.

```sh
shrews agents -install
```

Each other agent, or one repository only. `shrews agents` prints a skill in Markdown. Save it where your agent reads skills:

```sh
mkdir -p .agents/skills/shrews
shrews agents > .agents/skills/shrews/SKILL.md
```

The instructions tell the agent when to use each question, to look at a different branch with `-in` and not with a checkout, and to run `shrews merge` before a merge or a pull request.

MCP over stdio. It has one tool, and one call can hold several questions:

```sh
claude mcp add shrews -- shrews mcp
```

For other clients, the command is `shrews` with the argument `mcp`, or `-C /path/to/repo mcp`.

## The relationship view

`shrews graph` opens a page on localhost with folders, files or symbols, as a graph or as a matrix. Full lines are exact, broken lines are syntax. `shrews graph -html graph.html` writes one file that you can share. On a very large repository, the map after a change is the old one, with a note; `shrews graph -new` makes it new. The graph around a name is always current. [This is the graph of Shrews](https://kkuzar.github.io/Shrews/demo.html).

## Measured results

Claude Sonnet 5.6 answered code questions with four sets of tools. All answers of all sets were correct, so only the cost is different. The method and more numbers are on [the page](https://kkuzar.github.io/Shrews/docs.html#results).

| Cost of one task (tokens printed by the tools) | FFmpeg, egui, Python: 12 tasks, 2 runs | Linux: 12 tasks, 3 runs |
| --- | --- | --- |
| **Shrews** | **$0.0141 (595)** | **$0.0331 (1,642)** |
| Zoekt + SCIP | $0.0154 (684) | $0.0300 (1,243) |
| ripgrep | $0.0213 (1,454) | $0.0378 (1,718) |
| semble + codegraph + graphify | $0.0295 (2,845) | $0.0370 (2,462) |

The samples are small, so read Shrews and Zoekt + SCIP as equal. The Linux numbers of the other sets come from an earlier test. A mistake in our test script left 18 files of the Linux tasks without SCIP data in Shrews, so its cost there may be too high.

Time and disk space for the first index with v0.3:

| Repository | Time | Index | Memory |
| --- | --- | --- | --- |
| FFmpeg, 10,279 files | 4 s | 323 MB | 1 GB |
| Linux, 98,020 files | 1 min 49 s | 5.7 GB | 2.8 GB |
| Unreal Engine, 228,022 files, on an external USB disk | 4 min 30 s | 10 GB | 3.4 GB |

v0.4.6 is faster. On an internal SSD, 225,258 files of Unreal Engine take 1 min 4 s and 3.3 GB of memory; v0.4.2 needed 2 min 42 s. We did not measure the other rows again.

The first command after the update to v0.4.6 makes the index again. Your settings stay. For `[exact]` answers, run `shrews scip` again.

After that, a question takes about 0.1 s for FFmpeg and 0.6 s for Linux. For Unreal Engine on the USB disk it takes 27 to 39 s, because Shrews first looks for changed files.

## How we test it

- **Proofs.** [Lean](https://lean-lang.org) proves four properties of a model of the index, for all inputs: packed uses come back unchanged, a search reads the right block, a stop at any moment never joins words with a different state of the index, and an answer about a different branch or a worktree is the answer of a checkout. The proofs are in [proofs/Shrews.lean](proofs/Shrews.lean). A test compares the bytes of the model with those of the Go code.
- **Random cases.** The tests make random edits, commits, branches and worktrees, and compare each answer with that of a new index.

A proof is about the model, not about each line of Go, SQLite, Zoekt or tree-sitter. `make proofs` runs them; it needs Lean. CI does this for each change.

## Limits

- `[syntax]` uses are name matches. For common names, install a SCIP indexer.
- SCIP data is from the time of the run. In files that changed later, Shrews uses the syntax tree. `shrews scip` finds these files by their content, not by their times. A small change inside one line can stay unseen. Run `shrews scip` again after large changes.
- `find` compares words (with word stems), not ideas. An embeddings tool such as semble finds more when your words are not in the code.
- The tree-sitter port is not byte-for-byte equal to the C version. On about 3,850 real files it gave the same definitions in 14 of the languages, and small differences in C#, Kotlin, Swift and TypeScript, most of them in files with syntax that one of the grammars does not know. A file that does not parse stays in the text search.
- On a very large repository (the Linux kernel, 98,000 files) each question takes about 0.6 s, and more on a busy computer, because Shrews examines all files for changes. Without a focus, the symbol graph shows at most the 2,000 symbols with the most connections.
- Do not put the index on a network drive: SQLite locks are not reliable there.

## Help to improve Shrews

`shrews report -bench >> shrews.txt` writes the speed, the memory and the hit rates on your repository. Read the file, then put it in an issue. It is made for private code: counts are powers of ten, other numbers have one digit, and there is no name, path or unknown file type in it. Shrews never sends it.

Without `-bench`, the report has only the numbers of your earlier work. With it, Shrews also checks for changed files and then asks its own questions for at most 60 s. The numbers come from a local log. `shrews report -delete` removes the log, and `SHREWS_LOG=off` stops it.

## Develop

```sh
make build test lint    # also: race, cover, demo, snapshot
```

A tag `v*` starts the release: tests, archives for macOS, Linux and Windows (amd64, arm64), checksums, and a commit on `main` with the new `Casks/shrews.rb`. Do not edit that file by hand.

## Licence

MIT. The programs that Shrews includes keep their own licences (Apache-2.0, MIT and BSD); the release archives hold them in `NOTICES.txt`. The build tag `gotreesitter_no_copyleft` keeps GPL grammars out.
