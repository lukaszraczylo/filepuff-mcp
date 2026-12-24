package fuzzy

import (
	"math"
	"testing"
)

func TestLevenshteinDistance(t *testing.T) {
	tests := []struct {
		s1       string
		s2       string
		expected int
	}{
		{"", "", 0},
		{"", "abc", 3},
		{"abc", "", 3},
		{"abc", "abc", 0},
		{"abc", "abd", 1},
		{"kitten", "sitting", 3},
		{"saturday", "sunday", 3},
		{"book", "back", 2},
		{"café", "cafe", 1}, // Unicode handling
	}

	for _, tt := range tests {
		got := levenshteinDistance(tt.s1, tt.s2)
		if got != tt.expected {
			t.Errorf("levenshteinDistance(%q, %q) = %d, want %d", tt.s1, tt.s2, got, tt.expected)
		}
	}
}

func TestDamerauLevenshteinDistance(t *testing.T) {
	tests := []struct {
		s1       string
		s2       string
		expected int
	}{
		{"abc", "abc", 0},
		{"abc", "acb", 1}, // Transposition
		{"ca", "abc", 3},  // Delete a, delete b, insert c = 3 operations
		{"", "abc", 3},
	}

	for _, tt := range tests {
		got := DamerauLevenshteinDistance(tt.s1, tt.s2)
		if got != tt.expected {
			t.Errorf("DamerauLevenshteinDistance(%q, %q) = %d, want %d", tt.s1, tt.s2, got, tt.expected)
		}
	}
}

func TestJaroWinklerSimilarity(t *testing.T) {
	tests := []struct {
		s1       string
		s2       string
		minScore float64 // Minimum expected similarity
	}{
		{"", "", 1.0},
		{"abc", "abc", 1.0},
		{"martha", "marhta", 0.96},  // High similarity for transposition
		{"dixon", "dicksonx", 0.76}, // Moderate similarity
		{"", "abc", 0.0},
	}

	for _, tt := range tests {
		got := JaroWinklerSimilarity(tt.s1, tt.s2)
		if got < tt.minScore {
			t.Errorf("JaroWinklerSimilarity(%q, %q) = %.2f, want >= %.2f", tt.s1, tt.s2, got, tt.minScore)
		}
	}
}

func TestMatcher_Match(t *testing.T) {
	m := New(2) // Allow edit distance up to 2

	candidates := []string{
		"getUserName",
		"getUsername",
		"get_user_name",
		"getUserId",
		"setUserName",
		"findUser",
		"userName",
		"usernameField",
	}

	tests := []struct {
		query     string
		topMatch  string
		expectMin int
	}{
		{
			query:     "getUserName",
			expectMin: 3, // Exact + similar variants
			topMatch:  "getUserName",
		},
		{
			query:     "getuser",
			expectMin: 2, // Should match getUserName, getUsername at minimum
			topMatch:  "getUserName",
		},
		{
			query:     "username",
			expectMin: 2, // Case-insensitive matches
			topMatch:  "userName",
		},
	}

	for _, tt := range tests {
		matches := m.Match(tt.query, candidates)

		if len(matches) < tt.expectMin {
			t.Errorf("Match(%q) returned %d matches, want at least %d", tt.query, len(matches), tt.expectMin)
		}

		if len(matches) > 0 {
			// Top match should have highest score
			if matches[0].Score < matches[len(matches)-1].Score {
				t.Errorf("Match(%q) results not sorted by score", tt.query)
			}
		}
	}
}

func TestMatcher_EmptyQuery(t *testing.T) {
	m := New(2)
	candidates := []string{"test", "example"}

	matches := m.Match("", candidates)
	if matches != nil {
		t.Errorf("Match with empty query should return nil, got %v", matches)
	}
}

func TestMatcher_PrefixBonus(t *testing.T) {
	m := New(2)
	candidates := []string{
		"getUserName",  // prefix match
		"findUserName", // contains but not prefix
	}

	matches := m.Match("get", candidates)

	if len(matches) < 1 {
		t.Fatal("Expected at least one match")
	}

	// Prefix match should score higher
	if matches[0].Text != "getUserName" {
		t.Errorf("Expected prefix match to rank first, got %q", matches[0].Text)
	}
}

func TestMatcher_ExactMatchBonus(t *testing.T) {
	m := New(2)
	candidates := []string{
		"test",
		"testing",
		"tester",
	}

	matches := m.Match("test", candidates)

	if len(matches) < 1 {
		t.Fatal("Expected at least one match")
	}

	// Exact match should rank first
	if matches[0].Text != "test" {
		t.Errorf("Expected exact match to rank first, got %q", matches[0].Text)
	}

	// Exact match should have highest score
	if matches[0].Score < 2.0 { // Should have exact match bonus
		t.Errorf("Exact match score too low: %.2f", matches[0].Score)
	}
}

func TestContainsWordBoundary(t *testing.T) {
	tests := []struct {
		text     string
		query    string
		expected bool
	}{
		{"getUserName", "get", true},    // At start
		{"getUserName", "user", true},   // After lowercase->uppercase boundary
		{"get_user_name", "user", true}, // After underscore
		{"getUserName", "Name", true},   // After lowercase->uppercase
		{"getUserName", "ser", false},   // Middle of word
		{"", "test", false},             // Empty text
	}

	for _, tt := range tests {
		got := containsWordBoundary(tt.text, tt.query)
		if got != tt.expected {
			t.Errorf("containsWordBoundary(%q, %q) = %v, want %v", tt.text, tt.query, got, tt.expected)
		}
	}
}

func TestMatcher_UnicodeHandling(t *testing.T) {
	m := New(2)
	candidates := []string{
		"café",
		"resume",
		"naïve",
	}

	// Test with Unicode characters
	matches := m.Match("cafe", candidates)
	if len(matches) == 0 {
		t.Error("Expected matches for Unicode strings")
	}

	// Should find café with small edit distance
	found := false
	for _, match := range matches {
		if match.Text == "café" && match.Distance <= 2 {
			found = true
			break
		}
	}

	if !found {
		t.Error("Failed to fuzzy match Unicode string 'café'")
	}
}

func BenchmarkLevenshteinDistance(b *testing.B) {
	s1 := "the quick brown fox jumps over the lazy dog"
	s2 := "the quikc brown fox jumps ovver the lazy dog"

	b.ResetTimer()
	for i := range b.N {
		_ = levenshteinDistance(s1, s2)
		_ = i // use i to avoid unused warning
	}
}

func BenchmarkDamerauLevenshteinDistance(b *testing.B) {
	s1 := "the quick brown fox jumps over the lazy dog"
	s2 := "the quikc brown fox jumps ovver the lazy dog"

	b.ResetTimer()
	for i := range b.N {
		_ = DamerauLevenshteinDistance(s1, s2)
		_ = i
	}
}

func BenchmarkJaroWinklerSimilarity(b *testing.B) {
	s1 := "martha"
	s2 := "marhta"

	b.ResetTimer()
	for i := range b.N {
		_ = JaroWinklerSimilarity(s1, s2)
		_ = i
	}
}

func BenchmarkMatcher_Match(b *testing.B) {
	m := New(2)
	candidates := []string{
		"getUserName", "getUsername", "get_user_name", "getUserId",
		"setUserName", "findUser", "userName", "usernameField",
		"userAccount", "accountUser", "userProfile", "profileUser",
	}

	b.ResetTimer()
	for i := range b.N {
		_ = m.Match("getuser", candidates)
		_ = i
	}
}

// G10: camelCase boundaries must score even though matching is case-insensitive.
func TestMatcher_CamelCaseBoundaryBonus(t *testing.T) {
	m := New(3)
	got := m.Match("name", []string{"xname", "xName"})
	if len(got) != 2 || got[0].Text != "xName" {
		t.Fatalf("camelCase candidate must rank first, got %+v", got)
	}
	if got[0].Score <= got[1].Score {
		t.Errorf("camelCase score %v not above flat score %v", got[0].Score, got[1].Score)
	}
}

// G11: similarity and distance count runes, and equal scores sort deterministically.
func TestMatcher_RuneSimilarityAndStableOrder(t *testing.T) {
	tests := []struct {
		name  string
		query string
		cand  string
		want  float64
	}{
		{"multibyte substitution", "ñandu", "nandu", 0.8},
		{"identical multibyte", "日本語", "日本語", 1.0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := New(2).Match(tt.query, []string{tt.cand})
			if len(got) != 1 || math.Abs(got[0].Similarity-tt.want) > 1e-9 {
				t.Errorf("Match(%q,%q) = %+v, want similarity %v", tt.query, tt.cand, got, tt.want)
			}
		})
	}

	if d := levenshteinDistance("", "ñü"); d != 2 {
		t.Errorf("levenshteinDistance with empty side = %d, want 2", d)
	}

	cands := []string{"abd", "abc", "abe", "abf"}
	first := New(1).Match("abx", cands)
	for range 20 {
		again := New(1).Match("abx", cands)
		for i := range first {
			if first[i].Text != again[i].Text {
				t.Fatalf("unstable order: %v vs %v", first, again)
			}
		}
	}
	if first[0].Text != "abc" {
		t.Errorf("ties must sort by text, got %v", first)
	}
}

// G12: the integer division in Jaro follows the standard definition.
func TestJaroWinklerKnownValues(t *testing.T) {
	if got := JaroWinklerSimilarity("MARTHA", "MARHTA"); math.Abs(got-0.9611) > 1e-3 {
		t.Errorf("JaroWinkler(MARTHA, MARHTA) = %v, want about 0.9611", got)
	}
}
