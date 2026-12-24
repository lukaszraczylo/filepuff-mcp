package query

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/lukaszraczylo/mcp-filepuff/internal/parser"
)

func runMatch(t *testing.T, m *Matcher, reg *parser.Registry, q *ASTQuery, file, src string) []MatchResult {
	t.Helper()
	res, err := reg.Parse(context.Background(), file, []byte(src))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	out, err := m.Match(context.Background(), q, res.Tree, []byte(src), file)
	if err != nil {
		t.Fatalf("match: %v", err)
	}
	return out
}

func TestStructuralMatching(t *testing.T) {
	const goSrc = `package main

func main() {}

func run() error {
	if err != nil {
		return err
	}
	if a == a {
		x.foo(1, 2)
	}
	if a == b {
		y.foo()
	}
	z.bar()
	return nil
}

func (s *S) Start(n int) error { return nil }
`
	const pySrc = `class User:
    pass

def f(x):
    if x == x:
        obj.foo(1, 2)
    return x

def g(a, b):
    if a == b:
        pass
`
	const tsSrc = `function greet(name: string): string {
  if (name === name) {
    console.log(name);
  }
  return name;
}

class A {
  run() {
    this.items.push(1, 2);
  }
}
`
	tests := []struct {
		name     string
		lang     string
		file     string
		src      string
		pattern  string
		wantLine []int
	}{
		{"go func with result excludes main", "go", "a.go", goSrc, "func $NAME($$$) error", []int{5, 19}},
		{"go func empty body matches any", "go", "a.go", goSrc, "func $NAME() {}", []int{3, 5}},
		{"go if", "go", "a.go", goSrc, "if $COND { $$$ }", []int{6, 9, 12}},
		{"go call method", "go", "a.go", goSrc, "$X.foo($$$)", []int{10, 13}},
		{"go call method with args", "go", "a.go", goSrc, "$X.foo($A, $B)", []int{10}},
		{"go repeated metavar", "go", "a.go", goSrc, "$A == $A", []int{9}},
		{"go literal operator must match", "go", "a.go", goSrc, "$A != $B", []int{6}},
		{"python class", "python", "a.py", pySrc, "class $NAME: $$$BODY", []int{1}},
		{"python repeated metavar", "python", "a.py", pySrc, "$A == $A", []int{5}},
		{"python method call", "python", "a.py", pySrc, "$X.foo($$$)", []int{6}},
		{"python if", "python", "a.py", pySrc, "if $C:\n    $$$", []int{5, 10}},
		{"ts repeated metavar", "typescript", "a.ts", tsSrc, "$A === $A", []int{2}},
		{"ts member call", "typescript", "a.ts", tsSrc, "$X.push($$$)", []int{10}},
		{"ts if", "typescript", "a.ts", tsSrc, "if ($C) { $$$ }", []int{2}},
		{"ts function", "typescript", "a.ts", tsSrc, "function $N($$$): string { $$$ }", []int{1}},
	}

	reg := parser.NewRegistry()
	defer reg.Close()
	m := NewMatcher(reg)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q := &ASTQuery{Pattern: tt.pattern, Language: tt.lang}
			if n := m.PatternNotice(context.Background(), q); n != "" {
				t.Fatalf("pattern fell back to heuristic: %s", n)
			}
			var got []int
			for _, r := range runMatch(t, m, reg, q, tt.file, tt.src) {
				if r.Heuristic {
					t.Errorf("result at line %d marked heuristic", r.Location.Line)
				}
				got = append(got, r.Location.Line)
			}
			sort.Ints(got)
			if len(got) != len(tt.wantLine) {
				t.Fatalf("lines = %v, want %v", got, tt.wantLine)
			}
			for i := range got {
				if got[i] != tt.wantLine[i] {
					t.Fatalf("lines = %v, want %v", got, tt.wantLine)
				}
			}
		})
	}
}

func TestStructuralCaptures(t *testing.T) {
	reg := parser.NewRegistry()
	defer reg.Close()
	m := NewMatcher(reg)

	tests := []struct {
		name    string
		lang    string
		file    string
		src     string
		pattern string
		want    map[string]string
	}{
		{"go arbitrary names", "go", "a.go", "package p\nfunc _x() { obj.foo(1, 2, 3) }\n", "$RECV.foo($FIRST, $$$REST)",
			map[string]string{"RECV": "obj", "FIRST": "1", "REST": "2, 3"}},
		{"python arbitrary names", "python", "a.py", "obj.foo(1, 2)\n", "$O.foo($$$A)",
			map[string]string{"O": "obj", "A": "1, 2"}},
		{"ts arbitrary names", "typescript", "a.ts", "console.log(a, b);\n", "$OBJ.log($$$ARGS)",
			map[string]string{"OBJ": "console", "ARGS": "a, b"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rs := runMatch(t, m, reg, &ASTQuery{Pattern: tt.pattern, Language: tt.lang}, tt.file, tt.src)
			if len(rs) != 1 {
				t.Fatalf("got %d matches, want 1", len(rs))
			}
			for k, v := range tt.want {
				if got := rs[0].Captures[k].Text; got != v {
					t.Errorf("capture %s = %q, want %q", k, got, v)
				}
			}
		})
	}
}

func TestHeuristicFallbackNotice(t *testing.T) {
	reg := parser.NewRegistry()
	defer reg.Close()
	m := NewMatcher(reg)
	q := &ASTQuery{Pattern: "struct $NAME { $$$FIELDS }", Language: "go"}
	if n := m.PatternNotice(context.Background(), q); n != HeuristicNotice {
		t.Fatalf("notice = %q, want heuristic notice", n)
	}
	rs := runMatch(t, m, reg, q, "a.go", "package p\ntype S struct {\n\tA int\n}\n")
	if len(rs) != 1 || !rs[0].Heuristic {
		t.Fatalf("results = %+v, want one heuristic result", rs)
	}
	if out := FormatResults(rs, 0); !strings.Contains(out, HeuristicNotice) {
		t.Errorf("output lacks notice: %s", out)
	}
}

func TestFileFilters(t *testing.T) {
	reg := parser.NewRegistry()
	defer reg.Close()
	m := NewMatcher(reg)
	const src = "package p\nfunc A() {}\n"

	tests := []struct {
		name    string
		filters QueryFilters
		file    string
		want    int
	}{
		{"in_file base name", QueryFilters{InFile: "*_test.go"}, "/x/y/a_test.go", 1},
		{"in_file excludes", QueryFilters{InFile: "*_test.go"}, "/x/y/a.go", 0},
		{"in_file path glob", QueryFilters{InFile: "x/*/a.go"}, "x/y/a.go", 1},
		{"not_in_file excludes", QueryFilters{NotInFile: "*_test.go"}, "/x/y/a_test.go", 0},
		{"not_in_file keeps", QueryFilters{NotInFile: "*_test.go"}, "/x/y/a.go", 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q := &ASTQuery{Pattern: "func $N() {}", Language: "go", Filters: tt.filters}
			res, err := reg.Parse(context.Background(), "a.go", []byte(src))
			if err != nil {
				t.Fatal(err)
			}
			out, err := m.Match(context.Background(), q, res.Tree, []byte(src), tt.file)
			if err != nil {
				t.Fatal(err)
			}
			if len(out) != tt.want {
				t.Errorf("got %d matches, want %d", len(out), tt.want)
			}
		})
	}
}

func TestInvalidFilters(t *testing.T) {
	reg := parser.NewRegistry()
	defer reg.Close()
	m := NewMatcher(reg)

	tests := []struct {
		name    string
		filters QueryFilters
	}{
		{"bad regex", QueryFilters{NameMatches: "(["}},
		{"bad in_file glob", QueryFilters{InFile: "[a"}},
		{"bad not_in_file glob", QueryFilters{NotInFile: "[a"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q := &ASTQuery{Pattern: "func $N() {}", Language: "go", Filters: tt.filters}
			if err := q.Validate(); err == nil {
				t.Error("Validate returned nil")
			}
			res, err := reg.Parse(context.Background(), "a.go", []byte("package p\nfunc A() {}\n"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := m.Match(context.Background(), q, res.Tree, nil, "a.go"); err == nil {
				t.Error("Match returned nil error")
			}
		})
	}
}

func TestNameFilterGoTypeDeclaration(t *testing.T) {
	reg := parser.NewRegistry()
	defer reg.Close()
	m := NewMatcher(reg)
	q := &ASTQuery{
		Pattern: "type $N struct { $$$F }", Language: "go",
		Filters: QueryFilters{NameExact: "Server"},
	}
	rs := runMatch(t, m, reg, q, "a.go", "package p\ntype Server struct {\n\tA int\n}\ntype Other struct {\n\tB int\n}\n")
	if len(rs) != 1 || rs[0].Location.Line != 2 {
		t.Fatalf("results = %d, want the Server type only", len(rs))
	}
}

func TestFormatCapturesOrderedAndRuneSafe(t *testing.T) {
	reg := parser.NewRegistry()
	defer reg.Close()
	m := NewMatcher(reg)
	long := strings.Repeat("é", 40)
	src := "package p\nfunc _x() { first." + "foo(second, \"" + long + "\") }\n"
	rs := runMatch(t, m, reg, &ASTQuery{Pattern: "$ZZ.foo($AA, $MM)", Language: "go"}, "a.go", src)
	if len(rs) != 1 {
		t.Fatalf("got %d matches", len(rs))
	}
	for i := 0; i < 20; i++ {
		out := FormatResults(rs, 0)
		zz, aa, mm := strings.Index(out, "$ZZ="), strings.Index(out, "$AA="), strings.Index(out, "$MM=")
		if zz < 0 || zz >= aa || aa >= mm {
			t.Fatalf("captures not in source order: %s", out)
		}
		if strings.ContainsRune(out, '\uFFFD') {
			t.Fatalf("truncation split a rune: %s", out)
		}
	}
}
