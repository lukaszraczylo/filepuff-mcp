package parser

import (
	"context"
	"testing"

	"github.com/lukaszraczylo/mcp-filepuff/pkg/protocol"
)

func TestFindSymbolCandidates(t *testing.T) {
	r := NewRegistry()
	defer r.Close()

	// Two methods named String on different receivers, plus a unique func.
	content := `package main

type A struct{}

func (a A) String() string { return "a" }

type B struct{}

func (b B) String() string { return "b" }

func Unique() {}
`
	ctx := context.Background()
	result, err := r.Parse(ctx, "test.go", []byte(content))
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}

	t.Run("ambiguous name returns all candidates", func(t *testing.T) {
		got := FindSymbolCandidates(result.Tree, []byte(content), "test.go", "String", "")
		if len(got) != 2 {
			t.Fatalf("got %d candidates for String, want 2: %+v", len(got), got)
		}
		if got[0].StartLine >= got[1].StartLine {
			t.Errorf("candidates not in source order: %+v", got)
		}
	})

	t.Run("unique name returns one candidate", func(t *testing.T) {
		got := FindSymbolCandidates(result.Tree, []byte(content), "test.go", "Unique", "")
		if len(got) != 1 {
			t.Fatalf("got %d candidates for Unique, want 1: %+v", len(got), got)
		}
	})

	t.Run("missing name returns none", func(t *testing.T) {
		got := FindSymbolCandidates(result.Tree, []byte(content), "test.go", "Missing", "")
		if len(got) != 0 {
			t.Fatalf("got %d candidates for Missing, want 0", len(got))
		}
	})

	t.Run("FindSymbolRange returns first match", func(t *testing.T) {
		start, end, found := FindSymbolRange(result.Tree, []byte(content), "test.go", "String", "")
		if !found {
			t.Fatal("expected String to be found")
		}
		if start <= 0 || end < start {
			t.Errorf("invalid range: start=%d end=%d", start, end)
		}
	})
}

func TestExtractGoSymbols(t *testing.T) {
	r := NewRegistry()
	defer r.Close()

	content := `package main

// Hello prints a greeting
func Hello() {
	println("hello")
}

// Server handles requests
type Server struct {
	Port int
}

// Start starts the server
func (s *Server) Start() error {
	return nil
}

const MaxConnections = 100
var globalVar = "test"
`

	ctx := context.Background()
	result, err := r.Parse(ctx, "test.go", []byte(content))
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}

	symbols := ExtractSymbols(result.Tree, []byte(content), protocol.LangGo, "test.go")

	expectedSymbols := map[string]protocol.SymbolKind{
		"Hello":          protocol.SymbolFunction,
		"Server":         protocol.SymbolStruct,
		"(Server).Start": protocol.SymbolMethod,
		"MaxConnections": protocol.SymbolConstant,
		"globalVar":      protocol.SymbolVariable,
	}

	found := make(map[string]bool)
	for _, sym := range symbols {
		if expectedKind, ok := expectedSymbols[sym.Name]; ok {
			found[sym.Name] = true
			if sym.Kind != expectedKind {
				t.Errorf("symbol %s: expected kind %s, got %s", sym.Name, expectedKind, sym.Kind)
			}
		}
	}

	for name := range expectedSymbols {
		if !found[name] {
			t.Errorf("expected to find symbol %s", name)
		}
	}
}

// Grouped var/const specs declare multiple names on one spec (var a, b = 1, 2);
// every name must surface as its own symbol, not just the first.
// C++ in-class methods must be extracted as methods qualified by their class
// (Class::method), not misnamed after a parameter or dropped entirely.
func TestExtractCppMethods(t *testing.T) {
	r := NewRegistry()
	defer r.Close()
	content := "class User {\npublic:\n  void setName(const char* n) { name_ = n; }\n  int id() const { return id_; }\nprivate:\n  const char* name_;\n  int id_;\n};\n\nvoid freeFunc() {}\n"
	result, err := r.Parse(context.Background(), "u.cpp", []byte(content))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	syms := ExtractSymbols(result.Tree, []byte(content), protocol.LangCpp, "u.cpp")

	kindByName := make(map[string]protocol.SymbolKind, len(syms))
	for _, s := range syms {
		kindByName[s.Name] = s.Kind
	}
	if kindByName["User::setName"] != protocol.SymbolMethod {
		t.Errorf("setName: want method User::setName, got %v", kindByName)
	}
	if kindByName["User::id"] != protocol.SymbolMethod {
		t.Errorf("id: want method User::id, got %v", kindByName)
	}
	if kindByName["freeFunc"] != protocol.SymbolFunction {
		t.Errorf("freeFunc: want function, got %v", kindByName)
	}
	if _, leaked := kindByName["n"]; leaked {
		t.Errorf("parameter 'n' leaked as a symbol: %v", kindByName)
	}
}

// Function-local var/const declarations must NOT appear as top-level symbols
// (they flood the list and aren't package/module symbols).
func TestExtractSymbolsExcludesLocals(t *testing.T) {
	r := NewRegistry()
	defer r.Close()
	ctx := context.Background()

	t.Run("go", func(t *testing.T) {
		content := "package main\n\nvar TopLevel = 1\n\nfunc f() {\n\tvar localVar = 2\n\tconst localConst = 3\n\t_ = localVar\n\t_ = localConst\n}\n"
		result, err := r.Parse(ctx, "m.go", []byte(content))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		names := symbolNameSet(ExtractSymbols(result.Tree, []byte(content), protocol.LangGo, "m.go"))
		if !names["TopLevel"] {
			t.Errorf("expected TopLevel symbol, got %v", names)
		}
		if names["localVar"] || names["localConst"] {
			t.Errorf("function-local var/const leaked into symbols: %v", names)
		}
	})

	t.Run("js exported and module consts kept, locals dropped", func(t *testing.T) {
		content := "export const Exported = 1;\nconst ModuleConst = 2;\nfunction f() {\n  const localOne = 3;\n  return localOne;\n}\n"
		result, err := r.Parse(ctx, "m.js", []byte(content))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		names := symbolNameSet(ExtractSymbols(result.Tree, []byte(content), protocol.LangJavaScript, "m.js"))
		if !names["Exported"] || !names["ModuleConst"] {
			t.Errorf("expected Exported and ModuleConst symbols, got %v", names)
		}
		if names["localOne"] {
			t.Errorf("function-local const leaked into symbols: %v", names)
		}
	})
}

func symbolNameSet(syms []protocol.Symbol) map[string]bool {
	m := make(map[string]bool, len(syms))
	for _, s := range syms {
		m[s.Name] = true
	}
	return m
}

// An Elixir defstruct must be named after its enclosing module (%Mod{}),
// not the useless literal "defstruct".
func TestExtractElixirStructNamedByModule(t *testing.T) {
	r := NewRegistry()
	defer r.Close()

	content := "defmodule MyApp.User do\n  defstruct [:name, :email]\nend\n"
	result, err := r.Parse(context.Background(), "user.ex", []byte(content))
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}

	symbols := ExtractSymbols(result.Tree, []byte(content), protocol.LangElixir, "user.ex")
	var structName string
	found := false
	for _, s := range symbols {
		if s.Kind == protocol.SymbolStruct {
			structName = s.Name
			found = true
		}
	}
	if !found {
		t.Fatalf("no struct symbol extracted, got: %+v", symbols)
	}
	if structName != "%MyApp.User{}" {
		t.Errorf("struct name = %q, want %q", structName, "%MyApp.User{}")
	}
}

func TestExtractGoVarConstMultiName(t *testing.T) {
	r := NewRegistry()
	defer r.Close()

	content := `package main

var a, b = 1, 2

const (
	C, D = 3, 4
)
`
	ctx := context.Background()
	result, err := r.Parse(ctx, "test.go", []byte(content))
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}

	symbols := ExtractSymbols(result.Tree, []byte(content), protocol.LangGo, "test.go")
	want := map[string]protocol.SymbolKind{
		"a": protocol.SymbolVariable,
		"b": protocol.SymbolVariable,
		"C": protocol.SymbolConstant,
		"D": protocol.SymbolConstant,
	}
	got := make(map[string]protocol.SymbolKind)
	for _, sym := range symbols {
		got[sym.Name] = sym.Kind
	}
	for name, kind := range want {
		if got[name] != kind {
			t.Errorf("symbol %q: got kind %q, want %q (symbols: %+v)", name, got[name], kind, symbols)
		}
	}
}

func TestExtractJSSymbols(t *testing.T) {
	r := NewRegistry()
	defer r.Close()

	content := `
function greet(name) {
  console.log("Hello, " + name);
}

class User {
  constructor(name) {
    this.name = name;
  }

  getName() {
    return this.name;
  }
}

const MAX_USERS = 100;
let currentUser = null;
`

	ctx := context.Background()
	result, err := r.Parse(ctx, "test.js", []byte(content))
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}

	symbols := ExtractSymbols(result.Tree, []byte(content), protocol.LangJavaScript, "test.js")

	expectedSymbols := map[string]protocol.SymbolKind{
		"greet":       protocol.SymbolFunction,
		"User":        protocol.SymbolClass,
		"MAX_USERS":   protocol.SymbolVariable,
		"currentUser": protocol.SymbolVariable,
	}

	found := make(map[string]bool)
	for _, sym := range symbols {
		if expectedKind, ok := expectedSymbols[sym.Name]; ok {
			found[sym.Name] = true
			if sym.Kind != expectedKind {
				t.Errorf("symbol %s: expected kind %s, got %s", sym.Name, expectedKind, sym.Kind)
			}
		}
	}

	for name := range expectedSymbols {
		if !found[name] {
			t.Errorf("expected to find symbol %s", name)
		}
	}
}

func TestExtractPythonSymbols(t *testing.T) {
	r := NewRegistry()
	defer r.Close()

	content := `
def greet(name):
    """Greet a person by name."""
    print(f"Hello, {name}")

class User:
    """Represents a user."""

    def __init__(self, name):
        self.name = name

    def get_name(self):
        return self.name
`

	ctx := context.Background()
	result, err := r.Parse(ctx, "test.py", []byte(content))
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}

	symbols := ExtractSymbols(result.Tree, []byte(content), protocol.LangPython, "test.py")

	expectedSymbols := map[string]protocol.SymbolKind{
		"greet":    protocol.SymbolFunction,
		"User":     protocol.SymbolClass,
		"__init__": protocol.SymbolMethod,
		"get_name": protocol.SymbolMethod,
	}

	found := make(map[string]bool)
	for _, sym := range symbols {
		if expectedKind, ok := expectedSymbols[sym.Name]; ok {
			found[sym.Name] = true
			if sym.Kind != expectedKind {
				t.Errorf("symbol %s: expected kind %s, got %s", sym.Name, expectedKind, sym.Kind)
			}
		}
	}

	for name := range expectedSymbols {
		if !found[name] {
			t.Errorf("expected to find symbol %s", name)
		}
	}
}

func TestExtractCSymbols(t *testing.T) {
	r := NewRegistry()
	defer r.Close()

	content := `
#include <stdio.h>

struct Point {
    int x;
    int y;
};

void print_point(struct Point p) {
    printf("(%d, %d)\n", p.x, p.y);
}

int main() {
    struct Point p = {1, 2};
    print_point(p);
    return 0;
}
`

	ctx := context.Background()
	result, err := r.Parse(ctx, "test.c", []byte(content))
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}

	symbols := ExtractSymbols(result.Tree, []byte(content), protocol.LangC, "test.c")

	// Note: C symbol extraction is complex, checking for at least main and Point
	expectedSymbols := map[string]protocol.SymbolKind{
		"Point": protocol.SymbolStruct,
		"main":  protocol.SymbolFunction,
	}

	found := make(map[string]bool)
	for _, sym := range symbols {
		if expectedKind, ok := expectedSymbols[sym.Name]; ok {
			found[sym.Name] = true
			if sym.Kind != expectedKind {
				t.Errorf("symbol %s: expected kind %s, got %s", sym.Name, expectedKind, sym.Kind)
			}
		}
	}

	for name := range expectedSymbols {
		if !found[name] {
			t.Errorf("expected to find symbol %s", name)
		}
	}
}

func TestExtractElixirSymbols(t *testing.T) {
	r := NewRegistry()
	defer r.Close()

	content := `defmodule MyApp.User do
  @moduledoc """
  User module for the application.
  """

  defstruct [:name, :email]

  @doc """
  Creates a new user.
  """
  def new(name, email) do
    %__MODULE__{name: name, email: email}
  end

  defp validate(user) do
    # Private validation function
    user
  end

  defmacro is_user(term) do
    quote do
      is_struct(unquote(term), __MODULE__)
    end
  end
end

defprotocol Greeting do
  @doc "Greet the entity"
  def greet(entity)
end

defimpl Greeting, for: MyApp.User do
  def greet(user) do
    "Hello, #{user.name}!"
  end
end
`

	ctx := context.Background()
	result, err := r.Parse(ctx, "test.ex", []byte(content))
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}

	symbols := ExtractSymbols(result.Tree, []byte(content), protocol.LangElixir, "test.ex")

	// Check that we found some symbols
	if len(symbols) == 0 {
		t.Fatal("expected to find some symbols")
	}

	// Look for specific expected symbols - we focus on top-level constructs
	// that the current implementation can reliably extract
	expectedSymbols := map[string]protocol.SymbolKind{
		"MyApp.User": protocol.SymbolModule,
		"Greeting":   protocol.SymbolInterface,
	}

	found := make(map[string]bool)
	for _, sym := range symbols {
		for name, expectedKind := range expectedSymbols {
			if sym.Name == name {
				found[name] = true
				if sym.Kind != expectedKind {
					t.Errorf("symbol %s: expected kind %s, got %s", sym.Name, expectedKind, sym.Kind)
				}
			}
		}
	}

	for name := range expectedSymbols {
		if !found[name] {
			t.Errorf("expected to find symbol %s, found symbols: %v", name, symbols)
		}
	}

	// Verify we found the defstruct
	foundStruct := false
	for _, sym := range symbols {
		if sym.Kind == protocol.SymbolStruct {
			foundStruct = true
			break
		}
	}
	if !foundStruct {
		t.Error("expected to find a struct symbol")
	}
}

// symbolSet maps "kind name" to the 1-based line of each extracted symbol.
func symbolSet(t *testing.T, filename, content string) map[string]int {
	t.Helper()
	r := NewRegistry()
	defer r.Close()
	res, err := r.Parse(context.Background(), filename, []byte(content))
	if err != nil {
		t.Fatalf("parse %s: %v", filename, err)
	}
	if len(res.Errors) > 0 {
		t.Fatalf("syntax errors in %s: %+v", filename, res.Errors)
	}
	got := map[string]int{}
	for _, s := range ExtractSymbols(res.Tree, []byte(content), res.Language, filename) {
		got[string(s.Kind)+" "+s.Name] = s.Location.Line
	}
	return got
}

func TestExtractSymbols_Audit(t *testing.T) {
	tests := []struct {
		name     string
		filename string
		content  string
		want     []string
		absent   []string
	}{
		{
			name:     "elixir def defp defmacro",
			filename: "m.ex",
			content: `defmodule M do
  def foo(a), do: a
  defp bar(a) when a > 1 do a end
  def baz, do: 1
  defmacro mm(x), do: x
end
`,
			want: []string{"module M", "function foo", "function bar (private)", "function baz", "function mm (macro)"},
		},
		{
			name:     "go grouped types alias and interface methods",
			filename: "a.go",
			content: `package a

type (
	A struct{ X int }
	B interface {
		M() int
		N(x int)
	}
	C = A
)
`,
			want: []string{"struct A", "interface B", "type C", "method (B).M", "method (B).N"},
		},
		{
			name:     "go generic receivers",
			filename: "g.go",
			content: `package a

func (s *S[T]) Push() {}
func (s S[K, V]) Get() {}
func (S[T]) Z() {}
`,
			want: []string{"method (S).Push", "method (S).Get", "method (S).Z"},
		},
		{
			name:     "typescript declarations",
			filename: "c.ts",
			content: `abstract class A { m() {} abstract am(): void }
enum E { X }
namespace N { export function f() {} }
declare function df(x: number): void;
const arrow = (x: number) => x;
const { a, b: c } = obj;
interface I { m(x: number): void }
function outer() { const local = 1 }
const holder = () => { const inner = 2 }
`,
			want: []string{
				"class A", "method A.m", "method A.am", "enum E", "module N", "function f",
				"function df", "function arrow", "variable a", "variable c",
				"interface I", "method I.m", "function holder",
			},
			absent: []string{"variable local", "variable inner", "variable obj"},
		},
		{
			name:     "tsx parses jsx",
			filename: "c.tsx",
			content: `export function App(): JSX.Element {
  return <div className="x">{1}</div>
}
`,
			want: []string{"function App"},
		},
		{
			name:     "vue script block",
			filename: "h.vue",
			content: `<template><div>{{ x }}</div></template>
<script lang="ts">
function helper(a: number): number { return a }
</script>
`,
			want: []string{"function helper"},
		},
		{
			name:     "python decorated methods",
			filename: "d.py",
			content: `class A:
    @property
    def p(self): pass
    def m(self): pass
`,
			want: []string{"method p", "method m"},
		},
		{
			name:     "c definitions not references",
			filename: "e.c",
			content: `struct S { int x; };
struct S *make(struct S *p);
enum Color { RED };
union U { int a; };
typedef unsigned int uint;
`,
			want:   []string{"struct S", "enum Color", "struct U", "type uint", "function make"},
			absent: []string{},
		},
		{
			name:     "cpp namespace prototypes enum class using",
			filename: "f.cpp",
			content: `namespace ns { class C { public: void proto(); }; }
enum class EC { A };
using Alias = int;
`,
			want: []string{"module ns", "class C", "method C::proto", "enum EC", "type Alias"},
		},
		{
			name:     "rust impl methods and union",
			filename: "g.rs",
			content: `union U { a: u32 }
impl S { fn m(&self) {} }
trait Tr { fn req(&self); }
fn free() {}
`,
			want: []string{"struct U", "method m", "method req", "function free"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := symbolSet(t, tt.filename, tt.content)
			for _, w := range tt.want {
				if _, ok := got[w]; !ok {
					t.Errorf("missing symbol %q in %v", w, got)
				}
			}
			for _, a := range tt.absent {
				if _, ok := got[a]; ok {
					t.Errorf("unexpected symbol %q in %v", a, got)
				}
			}
		})
	}
}

func TestExtractSymbols_CStructReferencesNotSymbols(t *testing.T) {
	got := symbolSet(t, "e.c", "struct S { int x; };\nvoid f(struct S *a) { struct S b; }\n")
	count := 0
	for k := range got {
		if k == "struct S" {
			count++
		}
	}
	if len(got) != 2 || count != 1 {
		t.Errorf("want only the S definition and f, got %v", got)
	}
}

func TestExtractSymbols_VueRowsAreFilePositions(t *testing.T) {
	got := symbolSet(t, "h.vue", "<template><p/></template>\n<script>\n\nfunction helper() {}\n</script>\n")
	if line := got["function helper"]; line != 4 {
		t.Errorf("helper line = %d, want 4 (got %v)", line, got)
	}
}
