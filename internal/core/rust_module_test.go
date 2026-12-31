package core

import "testing"

func TestRustModuleDeclarations(t *testing.T) {
	src := []byte(`mod hidden;
pub mod exported;
mod inline {
    mod nested;
    fn helper() {}
}
`)
	defs, refs, err := parse("rust", src)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		name, kind, parent, signature string
		line, end                     int
	}{
		{"hidden", "module", "", "mod hidden;", 1, 1},
		{"exported", "module", "", "pub mod exported;", 2, 2},
		{"inline", "module", "", "mod inline", 3, 6},
		{"nested", "module", "inline", "mod nested;", 4, 4},
		{"helper", "function", "inline", "fn helper()", 5, 5},
	}
	if len(defs) != len(want) {
		t.Fatalf("got %d definitions, want %d: %+v", len(defs), len(want), defs)
	}
	for i, w := range want {
		d := defs[i]
		if d.Name != w.name || d.Kind != w.kind || d.Parent != w.parent || d.Sig != w.signature || d.Line != w.line || d.End != w.end {
			t.Errorf("definition %d = %+v, want %+v", i, d, w)
		}
	}
	if len(refs) != 0 {
		t.Errorf("declaration names should not be references: %+v", refs)
	}
}

func TestRefreshRustModules(t *testing.T) {
	x := setup(t)
	write(t, x.Root, "lib.rs", "pub(crate) mod render;\n")
	write(t, x.Root, "render/mod.rs", "pub mod view;\n")
	write(t, x.Root, "render/view.rs", "pub fn draw() {}\n")
	update(t, x, true)
	if _, err := x.db.Exec("DELETE FROM meta WHERE k='rustModules'; UPDATE def SET name='lib.rs', kind='file' WHERE name='render'"); err != nil {
		t.Fatal(err)
	}
	if st := update(t, x, false); st.Updated != 3 {
		t.Fatalf("expected only Rust sources to be refreshed: %+v", st)
	}
	has(t, ask(t, x, "show", "render"), "pub(crate) mod render;", "render/mod.rs")
	has(t, ask(t, x, "show", "view"), "render/view.rs")
	if st := update(t, x, false); st.Updated != 0 {
		t.Fatalf("repeated refresh: %+v", st)
	}
}
