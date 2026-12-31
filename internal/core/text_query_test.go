package core

import "testing"

func TestSearchWholePattern(t *testing.T) {
	x := setup(t)
	write(t, x.Root, "src/a.rs", "pub fn open_file() {}\npub fn unrelated() {}\nstruct Alpha;\nfn new() {}\n")
	write(t, x.Root, "src/b.rs", "pub fn unrelated() {}\n// open_file\ntrait Beta {}\nfn NEW() {}\n// publish\n")
	write(t, x.Root, "skip.rs", "pub fn open_file() {}\nfn new() {}\n")
	write(t, x.Root, "my folder/test.txt", "two  spaces\ntwo spaces\n")
	update(t, x, true)

	got := ask(t, x, "s", "lang:rust", "pub fn open_file", "-file:skip")
	has(t, got, "src/a.rs", "1 pub fn open_file")
	hasNot(t, got, "unrelated", "src/b.rs", "skip.rs", "separate terms")
	got = ask(t, x, "s", "struct Alpha|trait Beta")
	has(t, got, "src/a.rs", "struct Alpha", "src/b.rs", "trait Beta")
	hasNot(t, got, "separate terms", "unrelated")

	got = ask(t, x, "s", `(?:struct Alpha|trait Beta)\b`)
	has(t, got, "struct Alpha", "trait Beta")
	hasNot(t, got, "separate terms")
	got = ask(t, x, "s", `file:"my folder" two  spaces`)
	has(t, got, "1 two  spaces")
	hasNot(t, got, "2 two spaces", "separate terms")

	// Retry only after applying filters. The whole pattern exists elsewhere.
	got = ask(t, x, "s", "pub", "file:src/b", "fn", "open_file")
	has(t, got, "separate terms", "src/b.rs", "1 pub fn unrelated", "2 // open_file")
	hasNot(t, got, "src/a.rs", "skip.rs")
	got = ask(t, x, "s", `file:src/b "pub fn open_file"`)
	has(t, got, "no match")
	hasNot(t, got, "separate terms")
	got = ask(t, x, "s", `file:src/ fn new( case:yes`)
	has(t, got, "literal", "src/a.rs", "4 fn new()")
	hasNot(t, got, "src/b.rs", "skip.rs", "separate terms")
	has(t, ask(t, x, "s", "("), "literal", "fn new()")
	has(t, ask(t, x, "s", "absent["), "literal", "no match")
	got = ask(t, x, "s", `fn new\(`)
	has(t, got, "4 fn new()")
	hasNot(t, got, "literal", "separate terms")

	// A live match must also prevent the indexed files from broadening the result.
	write(t, x.Root, "src/live.rs", "pub fn publish() {}\n")
	update(t, x, false)
	hits, partial, err := x.Text(t.Context(), "pub fn publish")
	if err != nil || partial || len(hits) != 1 || hits[0].Path != "src/live.rs" {
		t.Errorf("hits %v, partial %v, err %v", hits, partial, err)
	}
}
