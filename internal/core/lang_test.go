package core

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// Each case lists all definitions as "kind Parent.Name first-last" and one call as "caller>callee".
var langCases = []struct{ file, src, defs, call string }{
	{"a.go", "package a\n\n// Store keeps data.\ntype Store struct{ n int }\n\nfunc (s *Store) Open(p string) error {\n\treturn load(p)\n}\n\nfunc load[T any](p T) error { return nil }\n\nconst Max = 3\n",
		"type Store 4-4|method Store.Open 6-8|function load 10-10|const Max 12-12", "Store.Open>load"},
	{"a.rs", "struct Store<T> { n: T }\nimpl<T> Store<T> {\n    pub fn open(&self) -> u8 {\n        load()\n    }\n}\nfn load() -> u8 { 1 }\ntrait Run { fn go(&self); }\nmacro_rules! m { () => {} }\nmod other;\nmod inner { }\n",
		"struct Store 1-1|method Store.open 3-5|function load 7-7|trait Run 8-8|method Run.go 8-8|macro m 9-9|module other 10-10|module inner 11-11", "Store.open>load"},
	{"a.c", "struct foo { int a; };\n#define MAX(a) (a)\nstatic struct foo *make_foo(int a)\n{\n\treturn alloc_foo(a);\n}\nenum bar { A };\n",
		"struct foo 1-1|macro MAX 2-2|function make_foo 3-6|enum bar 7-7", "make_foo>alloc_foo"},
	{"a.cpp", "namespace ns {\nclass Store {\n  int open() { return load(); }\n};\n}\nint ns::Store::close(int a) {\n  return this->open();\n}\n",
		"namespace ns 1-5|class ns.Store 2-4|method Store.open 3-3|method Store.close 6-8", "Store.open>load"},
	{"a.h", "class Store {\npublic:\n  int open() { return load(); }\n};\n", "class Store 1-4|method Store.open 3-3", "Store.open>load"},
	{"a.js", "class Store {\n  open(p) { return load(p); }\n}\nconst load = (p) => {\n  return p;\n};\nfunction main() { new Store().open(1); }\nconst MAX = 1;\n",
		"class Store 1-3|method Store.open 2-2|function load 4-6|function main 7-7|variable MAX 8-8", "Store.open>load"},
	{"a.ts", "interface Run { go(): void }\ntype Id = string;\nenum Color { Red }\nabstract class Store<T> {\n  open(p: T): T { return load(p); }\n}\nexport function load<T>(p: T): T { return p; }\n",
		"interface Run 1-1|method Run.go 1-1|type Id 2-2|enum Color 3-3|class Store 4-6|method Store.open 5-5|function load 7-7", "Store.open>load"},
	{"a.tsx", "export function App() {\n  return <div>{render(1)}</div>;\n}\n", "function App 1-3", "App>render"},
	{"a.py", "MAX = 1\n\nclass Store:\n    @property\n    def open(self):\n        return self.load(1)\n\ndef load(p):\n    x = 1\n    return x\n",
		"variable MAX 1-1|class Store 3-6|method Store.open 5-6|function load 8-10", "Store.open>load"},
	{"a.java", "interface Run { void go(); }\nclass Store<T> {\n  Store(int n) { }\n  int open(String p) {\n    return this.load(p);\n  }\n}\nenum Color { RED }\n",
		"interface Run 1-1|method Run.go 1-1|class Store 2-7|method Store.Store 3-3|method Store.open 4-6|enum Color 8-8", "Store.open>load"},
	{"a.kt", "class Store(val n: Int) {\n  fun open(p: String): Int {\n    return load(p)\n  }\n}\nobject Main\nfun load(p: String) = 1\n",
		"class Store 1-5|method Store.open 2-4|object Main 6-6|function load 7-7", "Store.open>load"},
	{"a.scala", "class Store(n: Int) {\n  def open(p: String): Int = load(p)\n}\ntrait Run\nobject Main {\n  def load(p: String): Int = 1\n}\n",
		"class Store 1-3|method Store.open 2-2|trait Run 4-4|object Main 5-7|method Main.load 6-6", "Store.open>load"},
	{"a.swift", "struct Store {\n  func open(p: String) -> Int {\n    return load(p)\n  }\n}\nprotocol Run { }\nfunc load(_ p: String) -> Int { return 1 }\n",
		"struct Store 1-5|method Store.open 2-4|interface Run 6-6|function load 7-7", "Store.open>load"},
	{"a.cs", "namespace N {\n  class Store {\n    int Open(string p) {\n      return Load(p);\n    }\n  }\n}\n", "class Store 2-6|method Store.Open 3-5", "Store.Open>Load"},
	{"a.rb", "module M\n  class Store\n    def open(p)\n      load_it(p)\n    end\n  end\nend\n", "module M 1-7|class M.Store 2-6|method Store.open 3-5", "Store.open>load_it"},
	{"a.php", "<?php\nclass Store {\n  function open($p) {\n    return load($p);\n  }\n}\n", "class Store 2-6|method Store.open 3-5", "Store.open>load"},
	{"a.zig", "const std = @import(\"std\");\nfn open(p: u8) u8 {\n    return load(p);\n}\n", "variable std 1-1|function open 2-4", "open>load"},
	{"a.dart", "class Store {\n  int open(String p) {\n    return this.x.load(p);\n  }\n  int get size => 1;\n}\nint load(String p) {\n  return 1;\n}\n",
		"class Store 1-6|method Store.open 2-4|method Store.size 5-5|function load 7-9", "Store.open>load"},
	{"a.lua", "function Store.open(p)\n  return load_it(p)\nend\nlocal function load_it(p) return 1 end\n", "function Store.open 1-3|function load_it 4-4", "Store.open>load_it"},
	{"a.sh", "open_it() {\n  load_it 1\n}\n", "function open_it 1-3", "open_it>load_it"},
	{"a.S", "SYM_FUNC_START(open_it)\n1:\tmov x0, x1\nlocal:\n\tbl load_it\n\tret\nSYM_FUNC_END(open_it)\n.macro save r\n\tnop\n.endm\nplain:\n\tret\n",
		"function open_it 1-6|macro save 7-9|function plain 10-12", "open_it>load_it"},
}

func TestParse(t *testing.T) {
	covered := map[string]bool{}
	for _, c := range langCases {
		t.Run(c.file, func(t *testing.T) {
			lang := langOf(c.file, []byte(c.src))
			covered[lang] = true
			defs, refs, err := parse(lang, []byte(c.src))
			if err != nil {
				t.Fatal(err)
			}
			var got, calls []string
			for _, d := range defs {
				got = append(got, fmt.Sprintf("%s %s %d-%d", d.Kind, d.full(), d.Line, d.End))
			}
			if s := strings.Join(got, "|"); s != c.defs {
				t.Errorf("definitions\n got %s\nwant %s", s, c.defs)
			}
			for _, r := range refs {
				if r.Call && r.Def >= 0 {
					calls = append(calls, defs[r.Def].full()+">"+r.Name)
				}
			}
			if !slices.Contains(calls, c.call) {
				t.Errorf("calls %v do not hold %s", calls, c.call)
			}
		})
	}
	for l := range grammars {
		if !covered[l] {
			t.Errorf("no test for %s", l)
		}
	}
}

func TestParseBrokenInput(t *testing.T) {
	for l := range grammars {
		for _, src := range []string{"", "(((((", "\xff\xfe{", "func (", "class {{{ def }}}"} {
			if _, _, err := parse(l, []byte(src)); err != nil {
				t.Errorf("%s %q: %v", l, src, err)
			}
		}
	}
}

func TestNameLine(t *testing.T) {
	defs, _, err := parse("c", []byte("// doc\nstatic int\nadd(int a)\n{\n\treturn a;\n}\n"))
	if err != nil || len(defs) != 1 {
		t.Fatal(defs, err)
	}
	if d := defs[0]; d.Doc != 1 || d.Line != 3 || d.End != 6 {
		t.Errorf("%+v", d)
	}
}

func TestDeepNesting(t *testing.T) {
	n := 300_000
	if _, _, err := parse("javascript", []byte("x = "+strings.Repeat("[", n)+strings.Repeat("]", n))); err == nil {
		t.Error("a very deep file must give an error, not a crash")
	}
}

func TestSignatureAndDoc(t *testing.T) {
	src := "package a\n\nvar x = 1\n\n// Open opens\n// the store.\nfunc Open(\n\tp string,\n) error {\n\treturn nil\n}\n"
	defs, _, err := parse("go", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	d := defs[1]
	if d.Sig != "func Open( p string, ) error" || d.Doc != 5 || d.Line != 7 {
		t.Errorf("got %+v", d)
	}
	if s := blockText([]byte(src), d); !strings.HasPrefix(s, "// Open opens") {
		t.Errorf("the block does not start with its comment: %q", s)
	}
}

func TestSplit(t *testing.T) {
	for in, want := range map[string]string{
		"parseHTTPRequest": "parse http request", "make_foo2": "make foo2", "ABC": "abc", "a/b.go": "a b go", "Store.Open": "store open", "你好": "你好",
	} {
		if got := strings.TrimSpace(split(in)); got != want {
			t.Errorf("split(%q) = %q, want %q", in, got, want)
		}
	}
}
