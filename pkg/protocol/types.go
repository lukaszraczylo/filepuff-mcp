// Package protocol defines shared types used across the MCP file operations server.
package protocol

import (
	"path/filepath"
	"strings"
)

// Location represents a position in a file.
type Location struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
}

// Range represents a range in a file.
type Range struct {
	Start Location `json:"start"`
	End   Location `json:"end"`
}

// SymbolKind represents the kind of a symbol.
type SymbolKind string

const (
	SymbolFunction  SymbolKind = "function"
	SymbolMethod    SymbolKind = "method"
	SymbolClass     SymbolKind = "class"
	SymbolStruct    SymbolKind = "struct"
	SymbolInterface SymbolKind = "interface"
	SymbolVariable  SymbolKind = "variable"
	SymbolConstant  SymbolKind = "constant"
	SymbolType      SymbolKind = "type"
	SymbolField     SymbolKind = "field"
	SymbolProperty  SymbolKind = "property"
	SymbolModule    SymbolKind = "module"
	SymbolPackage   SymbolKind = "package"
	SymbolEnum      SymbolKind = "enum"
	SymbolTrait     SymbolKind = "trait"
)

// Symbol represents a code symbol (function, class, variable, etc.).
type Symbol struct {
	Name     string     `json:"name"`
	Kind     SymbolKind `json:"kind"`
	Doc      string     `json:"doc,omitempty"`
	Location Location   `json:"location"`
}

// SyntaxError represents a syntax error in a file.
type SyntaxError struct {
	Message  string   `json:"message"`
	Location Location `json:"location"`
}

// Language represents a programming language.
type Language string

const (
	LangGo         Language = "go"
	LangTypeScript Language = "typescript"
	LangJavaScript Language = "javascript"
	LangPython     Language = "python"
	LangC          Language = "c"
	LangCpp        Language = "cpp"
	LangHTML       Language = "html"
	LangVue        Language = "vue"
	LangJSON       Language = "json"
	LangYAML       Language = "yaml"
	LangElixir     Language = "elixir"
	LangRust       Language = "rust"
	LangUnknown    Language = "unknown"
)

// languageExtensions is the single source of truth for which file extensions
// belong to each language.
var languageExtensions = map[Language][]string{
	LangGo:         {".go"},
	LangTypeScript: {".ts", ".tsx", ".mts", ".cts"},
	LangJavaScript: {".js", ".jsx", ".mjs", ".cjs"},
	LangPython:     {".py", ".pyw"},
	LangC:          {".c", ".h"},
	LangCpp:        {".cpp", ".cc", ".cxx", ".hpp", ".hxx", ".hh"},
	LangHTML:       {".html", ".htm"},
	LangVue:        {".vue"},
	LangJSON:       {".json"},
	LangYAML:       {".yaml", ".yml"},
	LangElixir:     {".ex", ".exs"},
	LangRust:       {".rs"},
}

// extensionLanguage is the reverse index of languageExtensions.
var extensionLanguage = func() map[string]Language {
	m := make(map[string]Language)
	for lang, exts := range languageExtensions {
		for _, ext := range exts {
			m[ext] = lang
		}
	}
	return m
}()

// DetectLanguage detects the language from a filename. The extension match is
// case-insensitive.
func DetectLanguage(filename string) Language {
	if lang, ok := extensionLanguage[strings.ToLower(filepath.Ext(filename))]; ok {
		return lang
	}
	return LangUnknown
}

// LanguageExtensions returns the file extensions of lang, or nil for an
// unknown language. The returned slice is a copy.
func LanguageExtensions(lang Language) []string {
	exts := languageExtensions[lang]
	if exts == nil {
		return nil
	}
	return append([]string(nil), exts...)
}

// ParseLanguage maps a user-supplied language name, including common aliases
// such as "c++", "ts" and "js", to a Language. It returns LangUnknown when the
// name is not recognised.
func ParseLanguage(name string) Language {
	switch n := strings.ToLower(strings.TrimSpace(name)); n {
	case "c++", "cxx", "cc":
		return LangCpp
	case "ts", "tsx":
		return LangTypeScript
	case "js", "jsx":
		return LangJavaScript
	case "py":
		return LangPython
	case "golang":
		return LangGo
	case "rs":
		return LangRust
	case "ex", "exs":
		return LangElixir
	case "yml":
		return LangYAML
	case "htm":
		return LangHTML
	default:
		if _, ok := languageExtensions[Language(n)]; ok {
			return Language(n)
		}
		return LangUnknown
	}
}
