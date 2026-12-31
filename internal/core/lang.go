package core

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	ts "github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars/bash"
	"github.com/odvcencio/gotreesitter/grammars/c"
	"github.com/odvcencio/gotreesitter/grammars/c_sharp"
	"github.com/odvcencio/gotreesitter/grammars/cpp"
	"github.com/odvcencio/gotreesitter/grammars/dart"
	golang "github.com/odvcencio/gotreesitter/grammars/go"
	"github.com/odvcencio/gotreesitter/grammars/java"
	"github.com/odvcencio/gotreesitter/grammars/javascript"
	"github.com/odvcencio/gotreesitter/grammars/kotlin"
	"github.com/odvcencio/gotreesitter/grammars/lua"
	"github.com/odvcencio/gotreesitter/grammars/php"
	"github.com/odvcencio/gotreesitter/grammars/python"
	"github.com/odvcencio/gotreesitter/grammars/ruby"
	"github.com/odvcencio/gotreesitter/grammars/rust"
	"github.com/odvcencio/gotreesitter/grammars/scala"
	"github.com/odvcencio/gotreesitter/grammars/swift"
	"github.com/odvcencio/gotreesitter/grammars/tsx"
	"github.com/odvcencio/gotreesitter/grammars/typescript"
	"github.com/odvcencio/gotreesitter/grammars/zig"
)

// Def is one definition. Lines are 1-based. Doc is the first line of the comment above it.
type Def struct {
	ID                            int64
	Name, Parent, Kind, Sig, File string
	lang                          string // of the file
	Doc, Line, End                int    // first line with its comment, line of the name, last line
	start                         int    // first line without its comment
	startByte, endByte, bodyFrom  int
}

// Ref collects the lines on which one definition (index Def, -1 = file scope) uses a name.
type Ref struct {
	Name  string
	Def   int
	Call  bool
	Lines []int
}

var grammars = map[string]func() *ts.Language{
	"bash": bash.Language, "c": c.Language, "csharp": c_sharp.Language, "cpp": cpp.Language, "dart": dart.Language,
	"go": golang.Language, "java": java.Language, "javascript": javascript.Language, "kotlin": kotlin.Language,
	"lua": lua.Language, "php": php.Language, "python": python.Language, "ruby": ruby.Language, "rust": rust.Language,
	"scala": scala.Language, "swift": swift.Language, "tsx": tsx.Language, "typescript": typescript.Language, "zig": zig.Language,
}

var extLang = map[string]string{
	".sh": "bash", ".bash": "bash", ".c": "c", ".h": "c", ".cs": "csharp", ".cc": "cpp", ".cpp": "cpp", ".cxx": "cpp",
	".hh": "cpp", ".hpp": "cpp", ".hxx": "cpp", ".dart": "dart", ".go": "go", ".java": "java", ".js": "javascript",
	".jsx": "javascript", ".mjs": "javascript", ".cjs": "javascript", ".kt": "kotlin", ".kts": "kotlin", ".lua": "lua",
	".php": "php", ".py": "python", ".pyi": "python", ".rb": "ruby", ".rs": "rust", ".scala": "scala", ".sc": "scala",
	".swift": "swift", ".tsx": "tsx", ".ts": "typescript", ".mts": "typescript", ".cts": "typescript", ".zig": "zig",
	".s": "asm", ".asm": "asm",
}

var cppHeader = regexp.MustCompile(`(?m)^\s*(class|namespace|template|using)\b[^;]*[<{:]|^\s*(public|private|protected):`)

func langOf(file string, src []byte) string {
	l := extLang[strings.ToLower(path.Ext(file))]
	if l == "c" && strings.HasSuffix(file, ".h") && cppHeader.Match(src) {
		return "cpp"
	}
	return l
}

// Grammars share most node names, so one table serves all of them.
var defKind = map[string]string{
	"function_declaration": "function", "function_definition": "function", "function_item": "function", "function_signature": "function",
	"function_signature_item": "function", "generator_function_declaration": "function", "local_function_statement": "function",
	"method_declaration": "method", "method_definition": "method", "method": "method", "singleton_method": "method",
	"getter_signature": "method", "setter_signature": "method", "constructor_signature": "method",
	"method_signature": "method", "abstract_method_signature": "method", "method_elem": "method",
	"constructor_declaration": "method", "init_declaration": "method", "secondary_constructor": "method",
	"class_declaration": "class", "class_definition": "class", "class_specifier": "class", "class": "class", "abstract_class_declaration": "class",
	"object_declaration": "object", "object_definition": "object", "companion_object": "object",
	"struct_specifier": "struct", "struct_item": "struct", "struct_declaration": "struct", "union_specifier": "union", "union_item": "union",
	"enum_specifier": "enum", "enum_item": "enum", "enum_declaration": "enum", "enum_definition": "enum",
	"trait_item": "trait", "trait_definition": "trait", "trait_declaration": "trait", "mixin_declaration": "class", "extension_declaration": "extension",
	"interface_declaration": "interface", "protocol_declaration": "interface", "record_declaration": "class",
	"type_spec": "type", "type_alias": "type", "type_alias_declaration": "type", "type_item": "type", "type_definition": "type", "alias_declaration": "type",
	"namespace_definition": "namespace", "internal_module": "namespace", "mod_item": "module", "module": "module",
	"macro_definition": "macro", "preproc_def": "macro", "preproc_function_def": "macro",
	"const_item": "const", "static_item": "const", "const_spec": "const",
	"variable_declarator": "variable", "var_spec": "variable", "variable_declaration": "variable", "assignment": "variable",
}

var typeKinds = []string{"class", "struct", "union", "enum", "trait", "interface", "type", "object", "namespace", "module", "extension"}

func isType(kind string) bool { return slices.Contains(typeKinds, kind) }

var callNodes = map[string]bool{
	"call_expression": true, "call": true, "method_invocation": true, "invocation_expression": true, "macro_invocation": true,
	"new_expression": true, "object_creation_expression": true, "function_call": true, "function_call_expression": true,
	"member_call_expression": true, "nullsafe_member_call_expression": true, "scoped_call_expression": true, "command": true,
	"constructor_invocation": true, "instance_expression": true,
}

func isIdent(t string) bool {
	return strings.HasSuffix(t, "identifier") || t == "constant" || t == "name" || t == "word" || t == "identifier_reference"
}

type walker struct {
	lang    *ts.Language
	name    string
	src     []byte
	defs    []Def
	refs    map[refKey]*Ref
	skip    map[uint32]bool // start bytes of names of definitions
	calls   map[uint32]bool // start bytes of names of call targets
	tooDeep bool
	body    int // Dart: the definition that owns the next function_body
}

type refKey struct {
	name string
	def  int
}

// leaf goes down from a declarator or a callee to the identifier that names it.
func (w *walker) leaf(n *ts.Node) *ts.Node {
	for n != nil {
		if n.NamedChildCount() == 0 {
			if isIdent(n.Type(w.lang)) {
				return n
			}
			return nil
		}
		var next *ts.Node
		for _, f := range []string{"declarator", "name", "field", "property", "attribute", "method", "macro", "function", "suffix"} {
			if next = n.ChildByFieldName(f, w.lang); next != nil {
				break
			}
		}
		for i := n.NamedChildCount() - 1; next == nil && i >= 0; i-- {
			ch := n.NamedChild(i)
			t := ch.Type(w.lang)
			if isIdent(t) || strings.HasSuffix(t, "declarator") || strings.HasSuffix(t, "expression") || strings.HasSuffix(t, "selector") || t == "navigation_suffix" || t == "command_name" {
				next = ch
			}
		}
		n = next
	}
	return nil
}

func (w *walker) field(n *ts.Node, names ...string) *ts.Node {
	for _, f := range names {
		if ch := n.ChildByFieldName(f, w.lang); ch != nil {
			return ch
		}
	}
	return nil
}

func (w *walker) defName(n *ts.Node) *ts.Node {
	if f := w.field(n, "name", "declarator", "left"); f != nil {
		return w.leaf(f)
	}
	for i := range n.NamedChildCount() {
		if ch := n.NamedChild(i); isIdent(ch.Type(w.lang)) {
			return ch
		}
	}
	return nil
}

func (w *walker) kind(n *ts.Node, t string, parent int) string {
	k := defKind[t]
	switch t {
	case "mod_item", "struct_specifier", "union_specifier", "enum_specifier", "class_specifier":
		if n.ChildByFieldName("body", w.lang) == nil {
			return "" // `struct foo *p` and `mod foo;` do not define foo
		}
	case "variable_declarator", "variable_declaration":
		v := w.field(n, "value")
		if v != nil && (strings.Contains(v.Type(w.lang), "function") || v.Type(w.lang) == "class") {
			return "function"
		}
		if parent >= 0 || (t == "variable_declarator" && w.name != "javascript" && w.name != "typescript" && w.name != "tsx") || (t == "variable_declaration" && w.name != "zig") {
			return ""
		}
	case "assignment":
		if parent >= 0 || w.name != "python" {
			return ""
		}
	case "const_spec", "var_spec":
		if parent >= 0 {
			return ""
		}
	case "class_declaration": // Swift and Kotlin use one node for several kinds
		for i := range min(n.ChildCount(), 4) {
			switch s := n.Child(i).Type(w.lang); s {
			case "struct", "enum", "extension", "interface":
				return s
			}
		}
	case "method_signature":
		if w.name == "dart" {
			return "" // a wrapper of the real signature
		}
	}
	if k == "function" && parent >= 0 && isType(w.defs[parent].Kind) && w.defs[parent].Kind != "namespace" && w.defs[parent].Kind != "module" {
		return "method"
	}
	return k
}

func (w *walker) owner(n *ts.Node, name *ts.Node, parent int, impl string) string {
	if r := n.ChildByFieldName("receiver", w.lang); r != nil { // Go
		s := strings.Trim(r.Text(w.src), "() ")
		if i := strings.IndexByte(s, '['); i > 0 {
			s = s[:i]
		}
		return strings.TrimLeft(s[strings.LastIndexByte(s, ' ')+1:], "*")
	}
	if p := name.Parent(); p != nil { // C++ `Store::open`, Lua `store.open`
		if s := w.field(p, "scope", "table"); s != nil && s.StartByte() != name.StartByte() {
			return s.Text(w.src)
		}
	}
	if impl != "" {
		return impl
	}
	if parent >= 0 {
		return w.defs[parent].Name
	}
	return ""
}

const maxDepth = 20_000 // the program cannot recover from a full stack

func (w *walker) walk(n *ts.Node, parent int, impl string, depth int) {
	if depth > maxDepth {
		w.tooDeep = true
		return
	}
	t := n.Type(w.lang)
	if t == "impl_item" {
		if ty := w.leaf(w.field(n, "type")); ty != nil {
			impl = ty.Text(w.src)
		} else if ty := w.field(n, "type"); ty != nil && ty.NamedChildCount() > 0 {
			impl = ty.NamedChild(0).Text(w.src)
		}
	}
	if k := w.kind(n, t, parent); k != "" {
		name := w.defName(n)
		text := ""
		if name != nil {
			text = name.Text(w.src)
		} else if t == "init_declaration" || t == "secondary_constructor" {
			text = "init"
		}
		if text != "" {
			d := Def{Name: text, Kind: k, start: int(n.StartPoint().Row) + 1, End: endLine(n), startByte: int(n.StartByte()), endByte: int(n.EndByte())}
			d.Line = d.start
			if name != nil {
				if k == "function" || k == "method" { // C style puts the type on the line above the name
					d.Line = int(name.StartPoint().Row) + 1
				}
				w.skip[name.StartByte()] = true
				d.Parent = w.owner(n, name, parent, impl)
			}
			if d.Parent != "" && k == "function" && (impl != "" || w.name == "cpp") {
				d.Kind = "method"
			}
			stop := int(n.EndByte())
			if b := w.field(n, "body"); b != nil {
				stop = int(b.StartByte())
			} else if w.name == "dart" {
				s := n.NextSibling()
				if p := n.Parent(); p != nil && p.Type(w.lang) == "method_signature" {
					s = p.NextSibling()
				}
				if s != nil && s.Type(w.lang) == "function_body" {
					d.End, d.endByte, w.body = endLine(s), int(s.EndByte()), len(w.defs)
				}
			}
			d.bodyFrom = stop
			d.Sig = clip(string(w.src[n.StartByte():stop]), stop < int(n.EndByte()))
			if kw, ok := strings.CutSuffix(t, "_spec"); ok { // Go: the keyword is in the parent node
				d.Sig = kw + " " + d.Sig
			}
			w.defs = append(w.defs, d)
			parent, impl = len(w.defs)-1, ""
		}
	}
	if t == "selector" && w.name == "dart" && n.NamedChildCount() > 0 && n.NamedChild(0).Type(w.lang) == "argument_part" {
		if id := w.leaf(n.PrevSibling()); id != nil {
			w.calls[id.StartByte()] = true
			if r := w.refs[refKey{id.Text(w.src), parent}]; r != nil {
				r.Call = true // the name came before its arguments
			}
		}
	}
	if callNodes[t] {
		target := w.field(n, "function", "method", "name", "macro", "constructor", "type")
		if target == nil && n.NamedChildCount() > 0 {
			target = n.NamedChild(0)
		}
		if id := w.leaf(target); id != nil {
			w.calls[id.StartByte()] = true
		}
	}
	cnt := n.NamedChildCount()
	if cnt == 0 && isIdent(t) && n.EndByte()-n.StartByte() > 1 && !w.skip[n.StartByte()] {
		w.ref(n, parent)
	}
	for i := range cnt {
		ch, owner := n.NamedChild(i), parent
		if w.name == "dart" && ch.Type(w.lang) == "function_body" {
			owner = w.body
		}
		w.walk(ch, owner, impl, depth+1)
	}
}

func (w *walker) ref(n *ts.Node, def int) {
	k := refKey{n.Text(w.src), def}
	r := w.refs[k]
	if r == nil {
		r = &Ref{Name: k.name, Def: def}
		w.refs[k] = r
	}
	line := int(n.StartPoint().Row) + 1
	if len(r.Lines) == 0 || r.Lines[len(r.Lines)-1] != line {
		r.Lines = append(r.Lines, line)
	}
	r.Call = r.Call || w.calls[n.StartByte()]
}

func endLine(n *ts.Node) int {
	p := n.EndPoint()
	if p.Column == 0 && p.Row > n.StartPoint().Row {
		return int(p.Row)
	}
	return int(p.Row) + 1
}

// clip makes a one-line signature. Without a body it keeps only the first line.
func clip(s string, hasBody bool) string {
	if !hasBody {
		s, _, _ = strings.Cut(s, "\n")
	}
	s = strings.TrimRight(strings.Join(strings.Fields(s), " "), " {:=")
	if r := []rune(s); len(r) > 160 {
		s = string(r[:157]) + "..."
	}
	return s
}

const parseTimeout = 10_000_000 // microseconds; one bad file must not stop the index

// parse returns the definitions and references of one file. If the parser fails, the file still has text search.
func parse(lang string, src []byte) (defs []Def, refs []Ref, err error) {
	if lang == "asm" {
		defs, refs = parseAsm(src)
	} else if g := grammars[lang]; g != nil {
		defer func() {
			if r := recover(); r != nil {
				defs, refs, err = nil, nil, fmt.Errorf("parser panic: %v", r)
			}
		}()
		p := ts.NewParser(g())
		p.SetTimeoutMicros(parseTimeout)
		tree, e := p.ParseStrict(src)
		if tree != nil {
			defer tree.Release()
		}
		if e != nil {
			return nil, nil, e
		}
		w := &walker{lang: g(), name: lang, src: src, refs: map[refKey]*Ref{}, skip: map[uint32]bool{}, calls: map[uint32]bool{}, body: -1}
		w.walk(tree.RootNode(), -1, "", 0)
		if w.tooDeep {
			return nil, nil, errors.New("the syntax tree is too deep")
		}
		defs = w.defs
		for _, r := range w.refs {
			refs = append(refs, *r)
		}
	}
	addDocs(defs, src)
	return defs, refs, nil
}

var commentLine = regexp.MustCompile(`^\s*(//|/\*|\*|#[^a-z]|#\[|--|;|@|""")`)

// addDocs attaches the comment lines directly above each definition.
func addDocs(defs []Def, src []byte) {
	lines := strings.Split(string(src), "\n")
	for i := range defs {
		d := &defs[i]
		d.Doc = d.start
		for d.Doc > 1 && d.start-d.Doc < 60 && commentLine.MatchString(lines[d.Doc-2]) {
			d.Doc--
		}
	}
}

var (
	asmStart = regexp.MustCompile(`^\s*(?:SYM_[A-Z_]*START[A-Z_]*|ENTRY)\(\s*([A-Za-z_]\w*)|^([A-Za-z_][\w$]*):`)
	asmMacro = regexp.MustCompile(`^\s*(?:\.macro\s+([A-Za-z_]\w*)|([A-Za-z_]\w*)\s+PROC\b)`)
	asmEnd   = regexp.MustCompile(`^\s*(?:SYM_[A-Z_]*END[A-Z_]*\(|ENDPROC\(|END\(|\.endm\b|\w+\s+ENDP\b)`)
	asmCall  = regexp.MustCompile(`^\s*(?:\w+:\s*)?(?:call|callq|bl|jal|jmp|b|tail)\s+([A-Za-z_]\w*)`)
)

// parseAsm uses line rules: assembly has no function node that a grammar can give.
func parseAsm(src []byte) (defs []Def, refs []Ref) {
	cur, explicit, off := -1, false, 0
	seen := map[refKey]int{}
	closeDef := func(end, at int) {
		if cur >= 0 {
			defs[cur].End, defs[cur].endByte = max(end, defs[cur].Line), at
		}
		cur, explicit = -1, false
	}
	lines := strings.SplitAfter(string(src), "\n")
	for i, l := range lines {
		name, kind, exp := "", "function", false
		if m := asmStart.FindStringSubmatch(l); m != nil {
			name, exp = m[1]+m[2], m[1] != ""
		} else if m := asmMacro.FindStringSubmatch(l); m != nil {
			name, exp = m[1]+m[2], true
			if m[1] != "" {
				kind = "macro"
			}
		}
		if name != "" && (exp || !explicit) {
			closeDef(i, off)
			defs = append(defs, Def{Name: name, Kind: kind, Sig: clip(l, false), Line: i + 1, start: i + 1, startByte: off, bodyFrom: off + len(l)})
			cur, explicit = len(defs)-1, exp
		} else if asmEnd.MatchString(l) {
			closeDef(i+1, off+len(l))
		} else if m := asmCall.FindStringSubmatch(l); m != nil {
			k := refKey{m[1], cur}
			j, ok := seen[k]
			if !ok {
				j = len(refs)
				seen[k] = j
				refs = append(refs, Ref{Name: m[1], Def: cur, Call: true})
			}
			refs[j].Lines = append(refs[j].Lines, i+1)
		}
		off += len(l)
	}
	closeDef(len(lines), len(src))
	return defs, refs
}
