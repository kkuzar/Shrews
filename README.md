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
shrews show Store.Open        # the source of one definition
shrews refs Open              # who uses it, and in which function
shrews calls Open             # what it calls, and who calls it
shrews s 'func.*Open lang:go' # text or regex search
shrews graph                  # the relationship view in your browser
```

`shrews` without a command needs a terminal. In a script, use `shrews index`. It prints a short result and ends; `shrews tui` opens the screen.

### The screen: `shrews tui`

[See each page as a recording.](https://kkuzar.github.io/Shrews/#tutorials)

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

An unknown key is an error. `max-size` in `.shrewsrc` is stronger than in `config.yaml`. The [reference](https://kkuzar.github.io/Shrews/#reference) has all rules, the files in `.shrews/`, and the formats of `graph -json` and MCP.

A file must pass the flags, `.shrewsrc` and `.shrews/config.yaml`. While the index is partial, `shrews status` and each empty answer say so.

## Connect an agent

Command line. This adds short instructions:

```sh
shrews agents -install        # Claude Code and Codex, for all repositories
shrews agents >> CLAUDE.md    # or AGENTS.md, for one repository
```

MCP over stdio. It has one tool, and one call can hold several questions:

```sh
claude mcp add shrews -- shrews mcp
```

For other clients, the command is `shrews` with the argument `mcp`, or `-C /path/to/repo mcp`.

## The relationship view

`shrews graph` opens a page on localhost with folders, files or symbols, as a graph or as a matrix. Full lines are exact, broken lines are syntax. `shrews graph -html graph.html` writes one file that you can share. [This is the graph of Shrews](https://kkuzar.github.io/Shrews/demo.html).

## Measured results

Claude Sonnet 5.6 answered code questions with four sets of tools. All answers of all sets were correct, so only the cost is different. The method and more numbers are on [the page](https://kkuzar.github.io/Shrews/).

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

After that, a question takes about 0.1 s for FFmpeg and 0.6 s for Linux. For Unreal Engine on the USB disk it takes 27 to 39 s, because Shrews first looks for changed files.

## Limits

- `[syntax]` uses are name matches. For common names, install a SCIP indexer.
- SCIP data is from the time of the run. In files that changed later, Shrews uses the syntax tree. `shrews scip` finds these files by their content, not by their times. A small change inside one line can stay unseen. Run `shrews scip` again after large changes.
- `find` compares words (with word stems), not ideas. An embeddings tool such as semble finds more when your words are not in the code.
- The tree-sitter port is not byte-for-byte equal to the C version. On about 3,850 real files it gave the same definitions in 14 of the languages, and small differences in C#, Kotlin, Swift and TypeScript, most of them in files with syntax that one of the grammars does not know. A file that does not parse stays in the text search.
- On a very large repository (the Linux kernel, 98,000 files) each question takes about 0.6 s, and more on a busy computer, because Shrews examines all files for changes. The symbol graph of the full kernel is too large for the view; give a focus or index a part.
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
