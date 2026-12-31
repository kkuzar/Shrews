# Fast index and a small graph

Status: approved and built. The numbers below come from v0.4.2 and from prototypes; the last part has the numbers of the final program.

## Why

The first index must be extremely fast. Today most of the 14 cores wait for one thread that writes the database. The graph uses too much memory. Both need a new format of the index, so we change it one time.

## What we measured

Mac Studio, 14 cores, 36 GB, internal disk. Most rows are one or two runs; the same program differs by about 10% between runs.

| Work | Today | Prototype |
| --- | --- | --- |
| First index, Unreal Engine (228,000 files) | 162 s | **61 s** |
| First index, a part of it (31,800 files) | 24 to 28 s | **8 to 9 s** |
| Database of Unreal Engine | 3.8 GB | 2.8 GB |
| Memory of the first index, Unreal Engine | 3.4 GB | 5.0 GB (worse, see Memory) |
| Uses of `FString` (104,235), database part only | 435 ms | 1.6 ms |
| Folder graph, Unreal Engine | 93 s, 6.2 GB | 46 s, 0.58 GB (still with the old format) |

Results that we compared, on the 31,800 files:

- All 6.6 million rows of uses are equal in the old and the new format.
- `find` gave the same results, order and scores for 4 questions.
- The new word splitter gave the same words for 231,781 texts (202 MB).
- The graph prototype gave the same 12,413 folder connections on 9,600 files, without SCIP data.

Where the time went, on the 31,800 files: without the table of uses 24 s became 10 s; without the table of words, 18 s; without the text index, no change.

## Goals

- First index of Unreal Engine on this machine: 70 s or less.
- After a change of one file, a question is not slower than today.
- Any graph of Unreal Engine: 1 GB or less.
- First index of Unreal Engine: not more memory than today (3.4 GB).
- The same answers as v0.4.2.

Not in this work: correct connections, new languages, a faster check for changes, the new TUI.

## Approaches

- **A. Keep the format, tune SQLite.** Small change, no new index. But the rows of uses alone cost more than half of the time.
- **B. Pack the uses in blocks, and write the words in a second database.** Recommended. This is what the prototype does.
- **C. Our own file format for everything.** Perhaps faster still, but we lose safe updates and SQL for the small tables. Too much code.

Splitting the words over 4 databases was not faster. Limiting the number of files that open at the same time was slower. We do neither.

## Design

### Uses

The table `ref`, its three indexes and the table `name` go away. A new table `post(seg, first, data)` holds blocks of about 16 KB. A block has names in order, and for each name its files, definitions and lines as small numbers. About 500,000 uses make one segment. Several threads sort and pack segments; one thread writes them.

- **Who uses a name:** read one or two blocks in each segment.
- **What a definition calls:** parse its file again. The file is on the disk and the index is current, so nothing is stored for this.
- **A changed file:** it gets a new number and its uses go in a new small segment. Uses with an old file number are ignored. At more than 100 segments, the small ones become one.

### Words

The table for `find` moves to `words.db`. One thread writes it while another writes the rest. Both databases hold the same change number. If a crash makes them different, Shrews makes `words.db` again.

### Splitting words

A regular expression took 15% of the processor time. A loop of about 30 lines replaces it.

### Queue and memory

A slow file blocks the others: one took 5 s. So more files may wait, but at most 64 MB of source, not a fixed number of files. The prototype had only the longer queue; the limit in MB is not measured yet. If the memory stays above 3.4 GB, the smaller queue comes back, at a cost of about 5 to 10 s on Unreal Engine.

### Graph

Definitions are kept as numbers, about 60 bytes each, and uses are read block by block. The result is stored in `link(from, to, n, exact)` for files, and in `top(def, n)` for the 2,000 most used definitions. It is made when somebody opens a graph for the first time, not by `shrews index`. Symbols around a name come from the blocks.

If the last calculation took more than 2 s, a change of files shows the stored map at once with the note `map from before the last change; press r to make it new`. `shrews graph -new` does the same. `refs` and `calls` never use the stored map.

## What users notice

- **One new index after the update.** Today the program stops and asks the user to delete the folder. The new version makes the index again by itself, says why, and keeps `config.yaml`. SCIP data must be imported again; the message says so.
- A symbol at the edge of the graph has no number of connections.
- The graph without a name orders symbols by the number of uses.

## Risks

1. Updates are not in the prototype. We build and measure them first: one changed file, 1,000 changed files, and 100 segments.
2. Symbols two or more steps from a popular name can be slow. If it takes more than 5 s on Unreal Engine, the view shows one step and loads more when the user asks.
3. An old and a new version of Shrews on one repository: the old one stops with its message about the format, as it does today.
4. Other machines have fewer cores and slower disks, so the gain is different there.

## Tests

- Old and new give equal uses, `refs`, `calls`, `find` and folder graphs on Shrews (with and without SCIP) and on a part of Unreal Engine, before the old code goes away.
- Blocks: empty, one name larger than a block, names with any bytes, random data there and back.
- Change, delete and rename a file; join segments; ask during an update.
- A crash between the two databases; an index of the old format.
- The splitter against the old pattern with random text.
- By hand on Unreal Engine: time and memory of the goals.

## Order of work

1. Splitter. No new format.
2. Uses in blocks, with updates. Measure.
3. Words in their own database, new index by itself after an update of Shrews. Measure.
4. Graph.

## Size

About 600 new lines and 350 removed lines, without tests. This is an estimate.

## Result

One run each, on the same machine, Unreal Engine with 225,258 files.

| Goal | Result |
| --- | --- |
| First index 70 s or less | 64 s |
| Memory of the first index 3.4 GB or less | 3.3 GB |
| Graph 1 GB or less | 14 s and 1.1 GB, a little more than the goal |
| A question after a change of one file not slower | 0.31 s, before 0.34 s (31,800 files) |

Different from the design:

- The graph of symbols still has its order by connections. A second table holds the edges between its 2,000 symbols.
- The memory came down with a smaller cache of SQLite and more garbage collection, not with a shorter queue.
- When most uses in the segments are old, all segments are written again. This took about 4 s.
- The report does not show the number of names, because the new format does not have it.
