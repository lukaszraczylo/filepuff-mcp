package lsp

import (
	"bytes"
	"fmt"

	json "github.com/goccy/go-json"
)

// InitializeParams are the parameters for the initialize request.
type InitializeParams struct {
	RootURI          string            `json:"rootUri"`
	Capabilities     Capabilities      `json:"capabilities"`
	WorkspaceFolders []WorkspaceFolder `json:"workspaceFolders"`
	ProcessID        int               `json:"processId"`
}

// WorkspaceFolder is one root of the workspace.
type WorkspaceFolder struct {
	URI  string `json:"uri"`
	Name string `json:"name"`
}

// Capabilities represents client capabilities.
type Capabilities struct {
	TextDocument TextDocumentClientCapabilities `json:"textDocument"`
	Workspace    WorkspaceClientCapabilities    `json:"workspace"`
}

// WorkspaceClientCapabilities represents workspace capabilities.
type WorkspaceClientCapabilities struct {
	WorkspaceFolders bool `json:"workspaceFolders"`
	Configuration    bool `json:"configuration"`
}

// TextDocumentClientCapabilities represents text document capabilities.
type TextDocumentClientCapabilities struct {
	Hover      HoverCapability      `json:"hover,omitempty"`
	Definition DefinitionCapability `json:"definition,omitempty"`
	References ReferencesCapability `json:"references,omitempty"`
	Rename     RenameCapability     `json:"rename"`

	PublishDiagnostics PublishDiagnosticsCapability `json:"publishDiagnostics"`
}

// RenameCapability represents rename capabilities.
type RenameCapability struct{}

// PublishDiagnosticsCapability represents publishDiagnostics capabilities.
type PublishDiagnosticsCapability struct{}

// HoverCapability represents hover capabilities.
type HoverCapability struct {
	ContentFormat []string `json:"contentFormat,omitempty"`
}

// DefinitionCapability represents definition capabilities.
type DefinitionCapability struct {
	LinkSupport bool `json:"linkSupport,omitempty"`
}

// ReferencesCapability represents references capabilities.
type ReferencesCapability struct{}

// InitializeResult is the result of the initialize request.
type InitializeResult struct {
	Capabilities ServerCapabilities `json:"capabilities"`
}

// ServerCapabilities represents server capabilities.
type ServerCapabilities struct {
	TextDocumentSync       SyncOptions `json:"textDocumentSync,omitempty"`
	HoverProvider          Capability  `json:"hoverProvider,omitempty"`
	DefinitionProvider     Capability  `json:"definitionProvider,omitempty"`
	ReferencesProvider     Capability  `json:"referencesProvider,omitempty"`
	DocumentSymbolProvider Capability  `json:"documentSymbolProvider,omitempty"`
	RenameProvider         Capability  `json:"renameProvider,omitempty"`
}

// Capability is a provider flag. Servers send either a boolean or an options
// object, and an options object means the feature is on.
type Capability bool

// UnmarshalJSON accepts true, false, null or an options object.
func (c *Capability) UnmarshalJSON(data []byte) error {
	t := bytes.TrimSpace(data)
	switch {
	case bytes.Equal(t, []byte("null")), bytes.Equal(t, []byte("false")):
		*c = false
	case bytes.Equal(t, []byte("true")), len(t) > 0 && t[0] == '{':
		*c = true
	default:
		return fmt.Errorf("invalid provider capability: %s", t)
	}
	return nil
}

// SyncOptions is the textDocumentSync capability. Servers send either a bare
// TextDocumentSyncKind number or a TextDocumentSyncOptions object.
type SyncOptions struct {
	Change    int
	OpenClose bool
}

// UnmarshalJSON accepts a number, an options object or null.
func (o *SyncOptions) UnmarshalJSON(data []byte) error {
	t := bytes.TrimSpace(data)
	if bytes.Equal(t, []byte("null")) {
		*o = SyncOptions{}
		return nil
	}
	if len(t) > 0 && t[0] == '{' {
		var obj struct {
			Change    int  `json:"change"`
			OpenClose bool `json:"openClose"`
		}
		if err := json.Unmarshal(t, &obj); err != nil {
			return fmt.Errorf("invalid textDocumentSync: %w", err)
		}
		*o = SyncOptions{Change: obj.Change, OpenClose: obj.OpenClose}
		return nil
	}
	var kind int
	if err := json.Unmarshal(t, &kind); err != nil {
		return fmt.Errorf("invalid textDocumentSync: %w", err)
	}
	*o = SyncOptions{Change: kind, OpenClose: true}
	return nil
}

// MarshalJSON writes the options object form.
func (o SyncOptions) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Change    int  `json:"change"`
		OpenClose bool `json:"openClose"`
	}{o.Change, o.OpenClose})
}

// Position represents a position in a document.
type Position struct {
	Line      int `json:"line"`      // 0-indexed
	Character int `json:"character"` // 0-indexed
}

// Range represents a range in a document.
type Range struct {
	Start Position `json:"start"`
	End   Position `json:"end"`
}

// Location represents a location in a document.
type Location struct {
	URI   string `json:"uri"`
	Range Range  `json:"range"`
}

// TextDocumentIdentifier identifies a text document.
type TextDocumentIdentifier struct {
	URI string `json:"uri"`
}

// TextDocumentPositionParams represents position parameters.
type TextDocumentPositionParams struct {
	TextDocument TextDocumentIdentifier `json:"textDocument"`
	Position     Position               `json:"position"`
}

// HoverParams are the parameters for the hover request.
type HoverParams struct {
	TextDocumentPositionParams
}

// HoverResult is the result of the hover request.
type HoverResult struct {
	Range    *Range        `json:"range,omitempty"`
	Contents MarkupContent `json:"contents"`
}

// MarkupContent represents markup content.
type MarkupContent struct {
	Kind  string `json:"kind"` // "plaintext" or "markdown"
	Value string `json:"value"`
}

// UnmarshalJSON accepts MarkupContent, a MarkedString (string or
// {language,value}) or an array of MarkedStrings, which hover may return.
func (m *MarkupContent) UnmarshalJSON(data []byte) error {
	t := bytes.TrimSpace(data)
	if len(t) == 0 || bytes.Equal(t, []byte("null")) {
		*m = MarkupContent{}
		return nil
	}
	switch t[0] {
	case '"':
		var str string
		if err := json.Unmarshal(t, &str); err != nil {
			return err
		}
		*m = MarkupContent{Kind: "plaintext", Value: str}
	case '[':
		var items []MarkupContent
		if err := json.Unmarshal(t, &items); err != nil {
			return err
		}
		parts := make([]string, 0, len(items))
		for _, it := range items {
			if it.Value != "" {
				parts = append(parts, it.Value)
			}
		}
		*m = MarkupContent{Kind: "plaintext", Value: joinNonEmpty(parts)}
	default:
		var obj struct {
			Kind     string `json:"kind"`
			Language string `json:"language"`
			Value    string `json:"value"`
		}
		if err := json.Unmarshal(t, &obj); err != nil {
			return err
		}
		*m = MarkupContent{Kind: obj.Kind, Value: obj.Value}
	}
	return nil
}

func joinNonEmpty(parts []string) string {
	var b bytes.Buffer
	for i, p := range parts {
		if i > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(p)
	}
	return b.String()
}

// DefinitionParams are the parameters for the definition request.
type DefinitionParams struct {
	TextDocumentPositionParams
}

// ReferenceParams are the parameters for the references request.
type ReferenceParams struct {
	TextDocumentPositionParams
	Context ReferenceContext `json:"context"`
}

// ReferenceContext represents reference context.
type ReferenceContext struct {
	IncludeDeclaration bool `json:"includeDeclaration"`
}

// TextDocumentItem represents a text document.
type TextDocumentItem struct {
	URI        string `json:"uri"`
	LanguageID string `json:"languageId"`
	Text       string `json:"text"`
	Version    int    `json:"version"`
}

// DidOpenTextDocumentParams are the parameters for didOpen.
type DidOpenTextDocumentParams struct {
	TextDocument TextDocumentItem `json:"textDocument"`
}

// DidCloseTextDocumentParams are the parameters for didClose.
type DidCloseTextDocumentParams struct {
	TextDocument TextDocumentIdentifier `json:"textDocument"`
}

// DocumentSymbol represents a symbol in a document.
type DocumentSymbol struct {
	Name           string           `json:"name"`
	Detail         string           `json:"detail,omitempty"`
	Children       []DocumentSymbol `json:"children,omitempty"`
	Range          Range            `json:"range"`
	SelectionRange Range            `json:"selectionRange"`
	Kind           int              `json:"kind"`
}

// SymbolInformation represents symbol information.
type SymbolInformation struct {
	Name          string   `json:"name"`
	ContainerName string   `json:"containerName,omitempty"`
	Location      Location `json:"location"`
	Kind          int      `json:"kind"`
}

// DocumentSymbolParams are the parameters for documentSymbol.
type DocumentSymbolParams struct {
	TextDocument TextDocumentIdentifier `json:"textDocument"`
}

// DidChangeTextDocumentParams are the parameters for didChange with a full-text change.
type DidChangeTextDocumentParams struct {
	TextDocument   VersionedTextDocumentIdentifier  `json:"textDocument"`
	ContentChanges []TextDocumentContentChangeEvent `json:"contentChanges"`
}

// VersionedTextDocumentIdentifier identifies a specific version of a document.
type VersionedTextDocumentIdentifier struct {
	URI     string `json:"uri"`
	Version int    `json:"version"`
}

// TextDocumentContentChangeEvent carries the full new text of a document.
type TextDocumentContentChangeEvent struct {
	Text string `json:"text"`
}

// RenameParams are the parameters for the rename request.
type RenameParams struct {
	TextDocumentPositionParams
	NewName string `json:"newName"`
}

// TextEdit is one text replacement.
type TextEdit struct {
	NewText string `json:"newText"`
	Range   Range  `json:"range"`
}

// WorkspaceEdit is the result of a rename request. Either Changes or
// DocumentChanges is set, depending on the server.
type WorkspaceEdit struct {
	Changes         map[string][]TextEdit `json:"changes,omitempty"`
	DocumentChanges []DocumentChange      `json:"documentChanges,omitempty"`
}

// DocumentChange is a TextDocumentEdit or a create/rename/delete file operation.
type DocumentChange struct {
	TextDocument *VersionedTextDocumentIdentifier `json:"textDocument,omitempty"`
	Kind         string                           `json:"kind,omitempty"`
	URI          string                           `json:"uri,omitempty"`
	OldURI       string                           `json:"oldUri,omitempty"`
	NewURI       string                           `json:"newUri,omitempty"`
	Edits        []TextEdit                       `json:"edits,omitempty"`
}

// Diagnostic is one problem reported by the server.
type Diagnostic struct {
	Code     json.RawMessage `json:"code,omitempty"`
	Source   string          `json:"source,omitempty"`
	Message  string          `json:"message"`
	Range    Range           `json:"range"`
	Severity int             `json:"severity,omitempty"` // 1 error, 2 warning, 3 info, 4 hint
}

// PublishDiagnosticsParams are the parameters for textDocument/publishDiagnostics.
type PublishDiagnosticsParams struct {
	// Version is the document version the diagnostics belong to; servers may omit it.
	Version     *int         `json:"version,omitempty"`
	URI         string       `json:"uri"`
	Diagnostics []Diagnostic `json:"diagnostics"`
}
