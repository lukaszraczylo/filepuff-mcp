package parser

import (
	"strings"
	"testing"

	"github.com/lukaszraczylo/mcp-filepuff/pkg/protocol"
)

// An inline block comment (code before it on the same line) must not cause the following
// line to be merged onto it — the line's terminator must survive.
func TestStripBlockCommentInlineNoLineMerge(t *testing.T) {
	got := StripContent("a := 1 /* note */\nb := 2\n", []StripFlag{StripBlockComments}, protocol.LangGo)
	want := "a := 1 \nb := 2\n"
	if got.Content != want {
		t.Fatalf("inline block comment must not merge lines.\nwant: %q\ngot:  %q", want, got.Content)
	}
}

// A standalone block-comment line (only whitespace before it) is removed in full,
// including its indentation and terminator — no stray blank/whitespace line left behind.
func TestStripBlockCommentStandaloneRemovesLine(t *testing.T) {
	got := StripContent("x\n\t/* c */\ny\n", []StripFlag{StripBlockComments}, protocol.LangGo)
	want := "x\ny\n"
	if got.Content != want {
		t.Fatalf("standalone block comment line must be removed cleanly.\nwant: %q\ngot:  %q", want, got.Content)
	}
}

// On a CRLF file, removing a standalone block-comment line must consume the full \r\n
// terminator rather than leaving a stray blank (bare-CR) line.
func TestStripBlockCommentCRLFNoStrayBlank(t *testing.T) {
	got := StripContent("code\r\n/* c */\r\nmore\r\n", []StripFlag{StripBlockComments}, protocol.LangGo)
	want := "code\r\nmore\r\n"
	if got.Content != want {
		t.Fatalf("CRLF standalone block comment must not leave a stray blank line.\nwant: %q\ngot:  %q", want, got.Content)
	}
}

// Stripping a hash-style license header must not greedily swallow the blank separator
// line that follows it.
func TestStripLicensePythonPreservesSeparatorBlank(t *testing.T) {
	got := StripContent("# Copyright 2024\n# License MIT\n\ncode\n", []StripFlag{StripLicense}, protocol.LangPython)
	want := "\ncode\n"
	if got.Content != want {
		t.Fatalf("python license strip must keep the blank separator.\nwant: %q\ngot:  %q", want, got.Content)
	}
}

// A multi-line TS named import must be removed in full, not just its first line.
func TestStripTSImportsMultiLine(t *testing.T) {
	src := "import {\n  a,\n  b,\n} from 'x';\nconst y = 1;\n"
	got := StripContent(src, []StripFlag{StripImports}, protocol.LangTypeScript)
	want := "const y = 1;\n"
	if got.Content != want {
		t.Fatalf("multi-line import must be fully removed.\nwant: %q\ngot:  %q", want, got.Content)
	}
}

// A side-effect import without a semicolon must not consume following code.
func TestStripTSImportsSideEffectNoRunaway(t *testing.T) {
	src := "import './setup'\nconst y = 1\n"
	got := StripContent(src, []StripFlag{StripImports}, protocol.LangTypeScript)
	want := "const y = 1\n"
	if got.Content != want {
		t.Fatalf("side-effect import must not swallow code.\nwant: %q\ngot:  %q", want, got.Content)
	}
}

// Blank/underscore/dot/aliased single Go imports must all be stripped.
func TestStripGoImportsSingleSpecForms(t *testing.T) {
	src := "package main\n\nimport _ \"embed\"\nimport . \"math\"\nimport m \"strings\"\n\nfunc main() {}\n"
	got := StripContent(src, []StripFlag{StripImports}, protocol.LangGo)
	for _, frag := range []string{`"embed"`, `"math"`, `"strings"`} {
		if containsStr(got.Content, frag) {
			t.Fatalf("single import %s not stripped, got:\n%s", frag, got.Content)
		}
	}
	if !containsStr(got.Content, "func main") {
		t.Fatalf("code removed, got:\n%s", got.Content)
	}
}

// A Go // line-comment license after build constraints: the license is removed
// while the build constraint is preserved above it.
func TestStripLicenseGoLineCommentAfterBuildTag(t *testing.T) {
	src := "//go:build linux\n\n// Copyright 2024 Acme\n// SPDX-License-Identifier: MIT\n\npackage main\n"
	got := StripContent(src, []StripFlag{StripLicense}, protocol.LangGo)
	if containsStr(got.Content, "Copyright") {
		t.Fatalf("line-comment license not stripped, got:\n%q", got.Content)
	}
	if !containsStr(got.Content, "//go:build linux") {
		t.Fatalf("build constraint must be preserved, got:\n%q", got.Content)
	}
	if !containsStr(got.Content, "package main") {
		t.Fatalf("code removed, got:\n%q", got.Content)
	}
}

func containsStr(s, sub string) bool { return strings.Contains(s, sub) }

func TestStripRegressions(t *testing.T) {
	tests := []struct {
		name  string
		flag  StripFlag
		lang  protocol.Language
		src   string
		want  string
		wasOK bool
	}{
		{"go string with comment markers", StripBlockComments, protocol.LangGo,
			"x := \"/* keep */\"\ny := `/* raw */`\nz := '*'\n/* gone */\n", "x := \"/* keep */\"\ny := `/* raw */`\nz := '*'\n", true},
		{"go line comment holding block opener", StripBlockComments, protocol.LangGo,
			"// see /* here\nfunc f() {}\n// end */\n", "// see /* here\nfunc f() {}\n// end */\n", false},
		{"rust nested block comment", StripBlockComments, protocol.LangRust,
			"fn a() {}\n/* outer /* inner */ still */\nfn b() {}\n", "fn a() {}\nfn b() {}\n", true},
		{"rust string with block opener", StripBlockComments, protocol.LangRust,
			"let s = \"/* x\";\nfn b() {}\n", "let s = \"/* x\";\nfn b() {}\n", false},
		{"python keeps non-docstring strings", StripBlockComments, protocol.LangPython,
			"X = \"\"\"\nsql\n\"\"\"\n\ndef f():\n    \"\"\"doc\"\"\"\n    return 1\n", "X = \"\"\"\nsql\n\"\"\"\n\ndef f():\n    return 1\n", true},
		{"python module and class docstrings", StripBlockComments, protocol.LangPython,
			"\"\"\"mod\"\"\"\nimport os\n\nclass A:\n    '''cls'''\n    x = 1\n", "import os\n\nclass A:\n    x = 1\n", true},
		{"python sole docstring stays", StripBlockComments, protocol.LangPython,
			"def f():\n    \"\"\"only\"\"\"\n", "def f():\n    \"\"\"only\"\"\"\n", false},
		{"python parenthesised import", StripImports, protocol.LangPython,
			"from a import (\n    b,\n    c,\n)\nx = 1\n", "x = 1\n", true},
		{"python import text inside string", StripImports, protocol.LangPython,
			"s = \"\"\"\nimport os\nfrom x import y\n\"\"\"\n", "s = \"\"\"\nimport os\nfrom x import y\n\"\"\"\n", false},
		{"go import text inside raw string", StripImports, protocol.LangGo,
			"package p\n\nvar s = `\nimport \"x\"\n`\n", "package p\n\nvar s = `\nimport \"x\"\n`\n", false},
		{"license mentioned in package doc stays", StripLicense, protocol.LangGo,
			"// Package p is under the MIT license.\npackage p\n", "// Package p is under the MIT license.\npackage p\n", false},
		{"plain license word not a header", StripLicense, protocol.LangGo,
			"// License handling helpers.\n\nfunc f() {}\n", "// License handling helpers.\n\nfunc f() {}\n", false},
		{"licensed under header removed", StripLicense, protocol.LangGo,
			"// Licensed under the Apache License.\n\npackage p\n", "\npackage p\n", true},
		{"crlf copyright header", StripLicense, protocol.LangGo,
			"/* Copyright 2024 */\r\n\r\npackage p\r\n", "package p\r\n", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := StripContent(tt.src, []StripFlag{tt.flag}, tt.lang)
			if got.Content != tt.want {
				t.Errorf("content\n got: %q\nwant: %q", got.Content, tt.want)
			}
			if (len(got.Stripped) > 0) != tt.wasOK {
				t.Errorf("stripped flags = %v, want removed=%v", got.Stripped, tt.wasOK)
			}
		})
	}
}
