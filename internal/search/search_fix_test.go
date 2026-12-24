package search

import (
	"context"
	"encoding/base64"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lukaszraczylo/mcp-filepuff/internal/config"
)

func newRealSearcher(t *testing.T, root string) *Searcher {
	t.Helper()
	cfg := config.Default()
	cfg.WorkspaceRoot = root
	s, err := New(cfg, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	if err != nil {
		t.Skip("ripgrep not installed")
	}
	return s
}

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func matchLine(path string, line int, text string) string {
	return fmt.Sprintf(`{"type":"match","data":{"path":{"text":%q},"lines":{"text":%q},"line_number":%d,"submatches":[{"match":{"text":"x"},"start":0,"end":1}]}}`+"\n", path, text+"\n", line)
}

func contextLine(path string, line int, text string) string {
	return fmt.Sprintf(`{"type":"context","data":{"path":{"text":%q},"lines":{"text":%q},"line_number":%d}}`+"\n", path, text+"\n", line)
}

// G1: a match line over 64KB must not fail the whole search.
func TestParseOutputLongLine(t *testing.T) {
	s := newTestSearcher(t)
	in := matchLine("a.go", 1, strings.Repeat("x", 200_000)) + matchLine("a.go", 2, "short")
	res, err := s.parseOutput(strings.NewReader(in), 0)
	if err != nil {
		t.Fatalf("parseOutput: %v", err)
	}
	if len(res.Results) != 2 {
		t.Fatalf("want 2 results, got %d", len(res.Results))
	}
	if len(res.Results[0].MatchText) > maxTextBytes {
		t.Errorf("match text not capped: %d bytes", len(res.Results[0].MatchText))
	}
}

// G8: non-UTF-8 paths and lines arrive as base64 "bytes" fields.
func TestParseOutputBytesFields(t *testing.T) {
	s := newTestSearcher(t)
	line := base64.StdEncoding.EncodeToString([]byte("caf\xe9 hit\n"))
	path := base64.StdEncoding.EncodeToString([]byte("dir/f\xffile.txt"))
	in := fmt.Sprintf(`{"type":"match","data":{"path":{"bytes":%q},"lines":{"bytes":%q},"line_number":3,"submatches":[]}}`+"\n", path, line)
	res, err := s.parseOutput(strings.NewReader(in), 0)
	if err != nil {
		t.Fatalf("parseOutput: %v", err)
	}
	if len(res.Results) != 1 {
		t.Fatalf("want 1 result, got %d", len(res.Results))
	}
	if got, want := res.Results[0].MatchText, "caf\uFFFD hit"; got != want {
		t.Errorf("MatchText = %q, want %q", got, want)
	}
	if got, want := res.Results[0].File, "dir/f\uFFFDile.txt"; got != want {
		t.Errorf("File = %q, want %q", got, want)
	}
}

// R2: results are sorted by file then line before the cap is applied.
func TestParseOutputSortedBeforeCap(t *testing.T) {
	s := newTestSearcher(t)
	in := matchLine("b.go", 2, "b2") + matchLine("a.go", 9, "a9") + matchLine("b.go", 1, "b1") + matchLine("a.go", 3, "a3")
	res, err := s.parseOutput(strings.NewReader(in), 3)
	if err != nil {
		t.Fatalf("parseOutput: %v", err)
	}
	var got []string
	for _, r := range res.Results {
		got = append(got, fmt.Sprintf("%s:%d", r.File, r.Line))
	}
	if want := []string{"a.go:3", "a.go:9", "b.go:1"}; !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
	if !res.Truncated {
		t.Error("Truncated = false, want true")
	}
}

// G5: after-context of a dropped match must not attach to the previous kept match.
func TestParseOutputAfterContextOfDroppedMatch(t *testing.T) {
	s := newTestSearcher(t)
	outside := filepath.Join(t.TempDir(), "out.txt")
	in := matchLine("a.go", 1, "kept") +
		matchLine(outside, 2, "dropped") + contextLine(outside, 3, "ctx of dropped")
	res, err := s.parseOutput(strings.NewReader(in), 0)
	if err != nil {
		t.Fatalf("parseOutput: %v", err)
	}
	if len(res.Results) != 1 {
		t.Fatalf("want 1 result, got %d", len(res.Results))
	}
	if after := res.Results[0].Context.After; len(after) != 0 {
		t.Errorf("after-context of a dropped match attached to a kept one: %v", after)
	}
}

func TestParseOutputAfterContextSameFile(t *testing.T) {
	s := newTestSearcher(t)
	in := matchLine("a.go", 1, "hit") + contextLine("a.go", 2, "after")
	res, err := s.parseOutput(strings.NewReader(in), 0)
	if err != nil {
		t.Fatalf("parseOutput: %v", err)
	}
	if after := res.Results[0].Context.After; len(after) != 1 || after[0] != "after" {
		t.Errorf("After = %v, want [after]", after)
	}
}

func TestValidateGlobs(t *testing.T) {
	tests := []struct {
		name    string
		globs   []string
		wantErr bool
	}{
		{"none", nil, false},
		{"include", []string{"*.go", "src/**/*.ts"}, false},
		{"exclude", []string{"!vendor/**"}, false},
		{"absolute", []string{"/etc/*"}, true},
		{"absolute exclude", []string{"!/etc/*"}, true},
		{"parent", []string{"../x/*.go"}, true},
		{"embedded parent", []string{"a/../../b"}, true},
		{"dotdot in name is fine", []string{"a..b/*.go"}, false},
		{"empty", []string{""}, true},
		{"bare bang", []string{"!"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateGlobs(tt.globs)
			if (err != nil) != tt.wantErr {
				t.Errorf("validateGlobs(%v) err = %v, wantErr %v", tt.globs, err, tt.wantErr)
			}
		})
	}
}

func TestBuildArgsFlags(t *testing.T) {
	root := t.TempDir()
	s := newTestSearcher(t)
	s.cfg.WorkspaceRoot = root
	s.cfg.RespectGitignore = true

	args := s.buildArgs(&Request{
		Pattern:       "p",
		Paths:         []string{"sub", filepath.Join(root, "abs"), "/definitely/outside"},
		Globs:         []string{"*.go", "!vendor/**"},
		IncludeHidden: true,
	})
	for _, want := range []string{"--no-config", "--no-require-git", "--hidden", "--glob=!.git/", "--glob=*.go", "--glob=!vendor/**",
		filepath.Join(root, "sub"), filepath.Join(root, "abs")} {
		if !slices.Contains(args, want) {
			t.Errorf("missing %q in %v", want, args)
		}
	}
	if slices.Contains(args, "/definitely/outside") || slices.Contains(args, "sub") {
		t.Errorf("paths must be absolute and allowed: %v", args)
	}

	s.cfg.RespectGitignore = false
	args = s.buildArgs(&Request{Pattern: "p"})
	if slices.Contains(args, "--no-require-git") || !slices.Contains(args, "--no-ignore") {
		t.Errorf("RespectGitignore=false args wrong: %v", args)
	}
	if slices.Contains(args, "--hidden") {
		t.Errorf("--hidden present without IncludeHidden: %v", args)
	}
	if !slices.Contains(args, "--glob=!.git/") {
		t.Errorf(".git exclusion must always be present: %v", args)
	}
}

// G2/R7: rg exit 2 with matches keeps the matches and adds a warning.
func TestSearchPartialFailureKeepsMatches(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file modes")
	}
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"ok.txt": "needle\n", "locked.txt": "needle\n"})
	if err := os.Chmod(filepath.Join(root, "locked.txt"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(root, "locked.txt"), 0o600) })

	res, err := newRealSearcher(t, root).Search(context.Background(), &Request{Pattern: "needle"})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(res.Results) != 1 || res.Results[0].File != "ok.txt" {
		t.Errorf("results = %+v, want ok.txt only", res.Results)
	}
	if len(res.Warnings) == 0 {
		t.Error("want a warning for the unreadable file")
	}
}

func TestSearchBadRegexIsError(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"a.txt": "x\n"})
	if _, err := newRealSearcher(t, root).Search(context.Background(), &Request{Pattern: "(", Regex: true}); err == nil {
		t.Fatal("want error for invalid regex")
	}
}

// G3: .gitignore applies outside a git repository.
func TestSearchGitignoreWithoutRepo(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{".gitignore": "ignored.txt\n", "ignored.txt": "needle\n", "seen.txt": "needle\n"})
	res, err := newRealSearcher(t, root).Search(context.Background(), &Request{Pattern: "needle"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Results) != 1 || res.Results[0].File != "seen.txt" {
		t.Errorf("results = %+v, want seen.txt only", res.Results)
	}
}

// G4: RIPGREP_CONFIG_PATH must not change behaviour.
func TestSearchIgnoresRipgrepConfig(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"a.txt": "NEEDLE\n"})
	cfgFile := filepath.Join(t.TempDir(), "rgrc")
	if err := os.WriteFile(cfgFile, []byte("--ignore-case\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RIPGREP_CONFIG_PATH", cfgFile)
	res, err := newRealSearcher(t, root).Search(context.Background(), &Request{Pattern: "needle"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Results) != 0 {
		t.Errorf("config leaked: got %+v", res.Results)
	}
}

// G7 and R11: relative paths resolve against the workspace root and dropped paths warn.
func TestSearchRelativePathsAndDropped(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"sub/a.txt": "needle\n", "other/b.txt": "needle\n"})
	res, err := newRealSearcher(t, root).Search(context.Background(), &Request{
		Pattern: "needle",
		Paths:   []string{"sub", "/definitely/outside"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Results) != 1 || res.Results[0].File != filepath.Join("sub", "a.txt") {
		t.Errorf("results = %+v, want sub/a.txt", res.Results)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "/definitely/outside") {
		t.Errorf("warnings = %v, want dropped-path notice", res.Warnings)
	}
}

// G9: hidden search skips .git internals.
func TestSearchHiddenSkipsGitDir(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{".git/config": "needle\n", ".hidden/x.txt": "needle\n"})
	res, err := newRealSearcher(t, root).Search(context.Background(), &Request{Pattern: "needle", IncludeHidden: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Results) != 1 || res.Results[0].File != filepath.Join(".hidden", "x.txt") {
		t.Errorf("results = %+v, want .hidden/x.txt only", res.Results)
	}
}

// Globs include and exclude; result paths carry no "./" prefix.
func TestSearchGlobsAndCleanPaths(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"a.go": "needle\n", "b.txt": "needle\n", "vendor/c.go": "needle\n"})
	s := newRealSearcher(t, root)
	tests := []struct {
		name  string
		globs []string
		want  []string
	}{
		{"none", nil, []string{"a.go", "b.txt", filepath.Join("vendor", "c.go")}},
		{"include", []string{"*.go"}, []string{"a.go", filepath.Join("vendor", "c.go")}},
		{"exclude", []string{"*.go", "!vendor/**"}, []string{"a.go"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := s.Search(context.Background(), &Request{Pattern: "needle", Globs: tt.globs})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, r := range res.Results {
				got = append(got, r.File)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("files = %v, want %v", got, tt.want)
			}
		})
	}
	if _, err := s.Search(context.Background(), &Request{Pattern: "x", Globs: []string{"../x"}}); err == nil {
		t.Error("want error for '..' glob")
	}
}

// G6/Z3: rg is stopped once enough matches are read.
func TestSearchStopsEarly(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"big.txt": strings.Repeat("needle\n", maxCollected+500)})
	res, err := newRealSearcher(t, root).Search(context.Background(), &Request{Pattern: "needle", MaxResults: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Results) != 10 || !res.Truncated {
		t.Errorf("got %d results truncated=%v, want 10 true", len(res.Results), res.Truncated)
	}
	if res.Total <= 10 {
		t.Errorf("Total = %d, want > 10", res.Total)
	}
	if len(res.Warnings) == 0 {
		t.Error("want a lower-bound warning when stopped early")
	}
	if res.Results[0].Line != 1 || res.Results[9].Line != 10 {
		t.Errorf("first page not the first lines: %d..%d", res.Results[0].Line, res.Results[9].Line)
	}
}

func TestSearchNeverReturnsGitFiles(t *testing.T) {
	tests := []struct {
		name string
		req  Request
	}{
		{"hidden with catch-all glob", Request{IncludeHidden: true, Globs: []string{"**"}}},
		{"hidden with positive glob", Request{IncludeHidden: true, Globs: []string{".git/**"}}},
		{"explicit .git path", Request{Paths: []string{".git"}, IncludeHidden: true}},
		{"explicit .git path no hidden", Request{Paths: []string{".git"}}},
		{"explicit .git subpath", Request{Paths: []string{".git/config"}}},
		{"explicit upper-case path", Request{Paths: []string{".GIT"}, IncludeHidden: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			writeFiles(t, root, map[string]string{".git/config": "needle\n", "a.txt": "needle\n"})
			req := tt.req
			req.Pattern = "needle"
			res, err := newRealSearcher(t, root).Search(context.Background(), &req)
			if err != nil {
				return
			}
			for _, r := range res.Results {
				if strings.Contains(strings.ToLower(filepath.ToSlash(r.File)), ".git/") {
					t.Errorf("result from .git: %s", r.File)
				}
			}
		})
	}
}

func TestHasGitComponent(t *testing.T) {
	tests := []struct {
		in   string
		want bool
	}{
		{".git", true}, {".git/config", true}, {"a/.GIT/x", true}, {"./.Git", true},
		{"a.git/x", false}, {".github/x", false}, {"a/b.txt", false}, {".gitignore", false},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			if got := hasGitComponent(tt.in); got != tt.want {
				t.Errorf("hasGitComponent(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}
