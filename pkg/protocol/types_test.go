package protocol

import "testing"

func TestDetectLanguage(t *testing.T) {
	tests := []struct {
		filename string
		expected Language
	}{
		{"main.go", LangGo},
		{"server.go", LangGo},
		{"index.ts", LangTypeScript},
		{"component.tsx", LangTypeScript},
		{"Button.tsx", LangTypeScript},
		{"app.js", LangJavaScript},
		{"component.jsx", LangJavaScript},
		{"Component.jsx", LangJavaScript},
		{"module.mjs", LangJavaScript},
		{"common.cjs", LangJavaScript},
		{"script.py", LangPython},
		{"app.pyw", LangPython},
		{"main.c", LangC},
		{"header.h", LangC},
		{"main.cpp", LangCpp},
		{"main.cc", LangCpp},
		{"main.cxx", LangCpp},
		{"header.hpp", LangCpp},
		{"header.hxx", LangCpp},
		{"index.html", LangHTML},
		{"page.htm", LangHTML},
		{"Component.vue", LangVue},
		{"app.ex", LangElixir},
		{"app_test.exs", LangElixir},
		{"mix.exs", LangElixir},
		{"unknown.txt", LangUnknown},
		{"README", LangUnknown},
		{"path/to/file.go", LangGo},
		{"path/to/file.ts", LangTypeScript},
		{"path/to/file.ex", LangElixir},
	}

	for _, tt := range tests {
		t.Run(tt.filename, func(t *testing.T) {
			result := DetectLanguage(tt.filename)
			if result != tt.expected {
				t.Errorf("DetectLanguage(%q) = %q, want %q", tt.filename, result, tt.expected)
			}
		})
	}
}

func TestLanguageTableConsistency(t *testing.T) {
	for _, lang := range []Language{LangGo, LangTypeScript, LangJavaScript, LangPython, LangC, LangCpp, LangHTML, LangVue, LangJSON, LangYAML, LangElixir, LangRust} {
		exts := LanguageExtensions(lang)
		if len(exts) == 0 {
			t.Fatalf("%s has no extensions", lang)
		}
		for _, ext := range exts {
			if got := DetectLanguage("f" + ext); got != lang {
				t.Errorf("DetectLanguage(f%s) = %s, want %s", ext, got, lang)
			}
		}
	}
	if got := DetectLanguage("MAIN.GO"); got != LangGo {
		t.Errorf("DetectLanguage is case-sensitive: got %s", got)
	}
	for in, want := range map[string]Language{"c++": LangCpp, "TypeScript": LangTypeScript, "js": LangJavaScript, "go": LangGo, "cobol": LangUnknown} {
		if got := ParseLanguage(in); got != want {
			t.Errorf("ParseLanguage(%q) = %s, want %s", in, got, want)
		}
	}
}
