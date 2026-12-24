package parser

import (
	"context"
	"strings"
	"testing"
)

// A decorated Python function must keep BOTH its decorator(s) and its def
// signature in the skeleton — previously only the first decorator survived and
// the signature was dropped.
func TestSkeletonPythonDecoratedFunction(t *testing.T) {
	r := NewRegistry()
	defer r.Close()

	src := "@app.route(\"/\")\n" +
		"def home():\n" +
		"    return \"hi\"\n"

	out, _, err := SkeletonFile(context.Background(), r, "app.py", []byte(src))
	if err != nil {
		t.Fatalf("SkeletonFile error: %v", err)
	}
	if !strings.Contains(out, "@app.route(\"/\")") {
		t.Errorf("skeleton lost decorator, got:\n%s", out)
	}
	if !strings.Contains(out, "def home():") {
		t.Errorf("skeleton lost def signature, got:\n%s", out)
	}
	if strings.Contains(out, "return \"hi\"") {
		t.Errorf("skeleton should elide the body, got:\n%s", out)
	}
}

// A plain (undecorated) Python function still renders its signature + body stub.
func TestSkeletonPythonPlainFunction(t *testing.T) {
	r := NewRegistry()
	defer r.Close()

	src := "def add(a, b):\n    return a + b\n"
	out, _, err := SkeletonFile(context.Background(), r, "m.py", []byte(src))
	if err != nil {
		t.Fatalf("SkeletonFile error: %v", err)
	}
	if !strings.Contains(out, "def add(a, b):") {
		t.Errorf("skeleton lost signature, got:\n%s", out)
	}
}

func TestSkeletonOutput(t *testing.T) {
	tests := []struct {
		name string
		file string
		src  string
		want string
	}{
		{
			"go spacing and brace space", "a.go",
			"package main\n\nimport \"fmt\"\n\n// Doc.\nfunc f(a int) int {\n\treturn a\n}\n\ntype T struct{}\n\nfunc (t T) M() {}\n",
			"package main\n\nimport \"fmt\"\n\n// Doc.\nfunc f(a int) int { ... }\n\ntype T struct{}\n\nfunc (t T) M() { ... }\n",
		},
		{
			"ts export function and abstract class", "a.ts",
			"/** d */\nexport function f(a: number): number {\n  return a;\n}\nexport abstract class A {\n  bar() { return 1; }\n}\n",
			"/** d */\nexport function f(a: number): number { ... }\nexport abstract class A {\n  bar() { ... }\n}\n",
		},
		{
			"ts namespace and arrow consts", "a.ts",
			"export namespace N {\n  export function g() { return 1 }\n}\nexport const h = (a: number) => {\n  return a;\n};\n",
			"export namespace N {\n  export function g() { ... }\n}\nexport const h = (a: number) => { ... };\n",
		},
		{
			"python nested class decorated multi-line signature", "a.py",
			"class A:\n    @property\n    def p(self,\n          y):\n        return 1\n\n    class Inner:\n        def m(self): return 2\n",
			"class A:\n    @property\n    def p(self,\n          y):\n        ...\n\n    class Inner:\n        def m(self):\n            ...\n",
		},
		{
			"rust impl trait mod", "a.rs",
			"/// d\n#[derive(Debug)]\nstruct S;\n\nimpl S {\n    pub fn new() -> Self {\n        S\n    }\n}\n\ntrait T {\n    fn a(&self);\n    fn b(&self) { 1; }\n}\n\nmod m {\n    pub fn z() { }\n}\n",
			"/// d\n#[derive(Debug)]\nstruct S;\n\nimpl S {\n    pub fn new() -> Self { ... }\n}\n\ntrait T {\n    fn a(&self);\n    fn b(&self) { ... }\n}\n\nmod m {\n    pub fn z() { ... }\n}\n",
		},
	}
	r := NewRegistry()
	defer r.Close()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _, err := SkeletonFile(context.Background(), r, tt.file, []byte(tt.src))
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("got:\n%q\nwant:\n%q", got, tt.want)
			}
		})
	}
}
