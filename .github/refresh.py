"""Measure the packaged CLI on synthetic data. Report only timings and counts."""
import json
from pathlib import Path
from statistics import median
import subprocess
import sys
import tempfile

with tempfile.TemporaryDirectory() as root:
    repo = Path(root)
    subprocess.run(["git", "init", "-q"], cwd=root, check=True)
    for i in range(200):
        folder = repo / str(i)
        folder.mkdir()
        for j in range(1000):
            (folder / f"{j}.txt").touch()
    src = repo / "src"
    src.mkdir()
    for i in range(53):
        (src / f"{i}.rs").write_text(f"pub fn item_{i}_end() {{}}\npub fn unrelated() {{}}\n")

    def run(*args):
        return subprocess.check_output([sys.argv[1], *args], cwd=root, text=True)

    run("index")
    for _ in range(3):
        run("s", "pub fn item_0_end")
    counts = []
    for i in range(53):
        term = f"pub fn item_{i}_end"
        lines = run("s", term, "file:^src/").splitlines()
        assert lines == [f"src/{i}.rs", f"  1 {term}() {{}}"], lines
        counts.append(len(lines) - 1)

    events = [json.loads(line) for line in (repo / ".shrews/log.jsonl").read_text().splitlines()]
    cold = next(e for e in events if e["cmd"] == 1)
    assert cold["files"] == 200053, cold
    print("cold ms", cold["ms"], "listing ms", cold.get("list", 0))
    updates = [e for e in events if e["cmd"] == 2]
    queries = [e for e in events if e["cmd"] == 5]
    assert len(updates) == len(queries) == 56
    for label, part, files in [("full", slice(0, 3), 200053), ("filtered", slice(3, None), 53)]:
        assert all(e["files"] == files for e in updates[part])
        print(label, "median listing ms", median(e.get("list", 0) for e in updates[part]),
              "median search ms", median(e["ms"] for e in queries[part]))
    print("synthetic queries", len(counts), "median matching lines", median(counts))
