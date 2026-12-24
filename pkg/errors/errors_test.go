package errors

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSanitizeError(t *testing.T) {
	structured := New(ErrInvalidEdit, "bad edit").WithRemediation("fix it")
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, ""},
		{"structured with code", structured, "[1302] bad edit. fix it"},
		{"structured no remediation", New(ErrInternal, "boom"), "[1900] boom"},
		{"wrapped structured hides wrapper", fmt.Errorf("open /secret/path: %w", structured), "[1302] bad edit. fix it"},
		{"joined structured", errors.Join(errors.New("x"), structured), "[1302] bad edit. fix it"},
		{"plain", errors.New("plain"), "plain"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SanitizeError(tt.err); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSanitizeErrorTruncatesOnRuneBoundary(t *testing.T) {
	for _, prefix := range []string{"", "a", "ab", "abc"} {
		t.Run(fmt.Sprintf("prefix_%d", len(prefix)), func(t *testing.T) {
			msg := prefix + strings.Repeat("é世", 200)
			got := SanitizeError(errors.New(msg))
			if !utf8.ValidString(got) {
				t.Fatalf("invalid UTF-8 in %q", got)
			}
			if !strings.HasSuffix(got, "...") {
				t.Errorf("missing ellipsis: %q", got)
			}
		})
	}
}

func TestIsAndGetCodeWrapped(t *testing.T) {
	wrapped := fmt.Errorf("ctx: %w", New(ErrNodeNotFound, "x"))
	tests := []struct {
		name     string
		err      error
		wantIs   bool
		wantCode ErrorCode
	}{
		{"nil", nil, false, 0},
		{"plain", errors.New("p"), false, 0},
		{"direct", New(ErrNodeNotFound, "x"), true, ErrNodeNotFound},
		{"wrapped", wrapped, true, ErrNodeNotFound},
		{"double wrapped", fmt.Errorf("again: %w", wrapped), true, ErrNodeNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Is(tt.err, ErrNodeNotFound); got != tt.wantIs {
				t.Errorf("Is = %v, want %v", got, tt.wantIs)
			}
			if got := GetCode(tt.err); got != tt.wantCode {
				t.Errorf("GetCode = %v, want %v", got, tt.wantCode)
			}
		})
	}
}

func TestQueryAndLSPConstructors(t *testing.T) {
	cause := errors.New("bad")
	tests := []struct {
		err  error
		name string
		code ErrorCode
	}{
		{NewParserNotFound("klingon"), "parser not found", ErrParserNotFound},
		{NewInvalidQuery("pattern is required"), "invalid query", ErrInvalidQuery},
		{NewQueryCompile("$$", cause), "query compile", ErrQueryCompile},
		{NewQueryTimeout(cause), "query timeout", ErrQueryTimeout},
		{NewLSPTimeout("hover", cause), "lsp timeout", ErrLSPTimeout},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var se *StructuredError
			if !errors.As(tt.err, &se) || se.Code != tt.code {
				t.Fatalf("code = %v, want %v", GetCode(tt.err), tt.code)
			}
			if !strings.HasPrefix(se.UserMessage(), fmt.Sprintf("[%d]", tt.code)) {
				t.Errorf("UserMessage = %q", se.UserMessage())
			}
		})
	}
}
