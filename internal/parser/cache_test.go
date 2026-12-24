package parser

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/cespare/xxhash/v2"

	"github.com/lukaszraczylo/mcp-filepuff/pkg/protocol"
)

// TestLRUCacheEviction tests that the LRU cache properly evicts old entries.
func TestLRUCacheEviction(t *testing.T) {
	registry := NewRegistry()
	ctx := context.Background()

	// Create 101 unique Go files (cache size is 100)
	for i := 0; i < 101; i++ {
		content := []byte(fmt.Sprintf("package main\n\nfunc test%d() {}\n", i))
		filename := "test.go"

		_, err := registry.Parse(ctx, filename, content)
		if err != nil {
			t.Fatalf("Parse failed for iteration %d: %v", i, err)
		}
	}

	// The LRU cache should have evicted the oldest entry
	// Verify cache size is capped at 100
	cacheLen := registry.cache.Len()
	if cacheLen > 100 {
		t.Errorf("Cache size %d exceeds max size 100", cacheLen)
	}
}

// TestCacheHit tests that repeated parsing of the same content uses cache.
func TestCacheHit(t *testing.T) {
	registry := NewRegistry()
	ctx := context.Background()

	content := []byte("package main\n\nfunc test() {}\n")
	filename := "test.go"

	// First parse
	result1, err := registry.Parse(ctx, filename, content)
	if err != nil {
		t.Fatalf("First parse failed: %v", err)
	}

	// Second parse should use cache
	result2, err := registry.Parse(ctx, filename, content)
	if err != nil {
		t.Fatalf("Second parse failed: %v", err)
	}

	// The tree should be the same object (cached)
	if result1.Tree != result2.Tree {
		t.Error("Expected cached tree to be reused, but got different tree objects")
	}
}

// TestContentHashCollisionResistance tests that different content produces different hashes.
func TestContentHashCollisionResistance(t *testing.T) {
	testCases := []struct {
		name     string
		content1 []byte
		content2 []byte
	}{
		{
			name:     "different content",
			content1: []byte("package main"),
			content2: []byte("package test"),
		},
		{
			name:     "same prefix different suffix",
			content1: []byte("package main\nfunc a() {}"),
			content2: []byte("package main\nfunc b() {}"),
		},
		{
			name:     "different length",
			content1: []byte("short"),
			content2: []byte("much longer content here"),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			hash1 := fmt.Sprintf("%016x", xxhash.Sum64(tc.content1))
			hash2 := fmt.Sprintf("%016x", xxhash.Sum64(tc.content2))

			if hash1 == hash2 {
				t.Errorf("Hash collision: %s == %s for different content", hash1, hash2)
			}
		})
	}
}

// TestContentHashConsistency tests that the same content always produces the same hash.
func TestContentHashConsistency(t *testing.T) {
	content := []byte("package main\n\nfunc test() {}\n")

	hash1 := fmt.Sprintf("%016x", xxhash.Sum64(content))
	hash2 := fmt.Sprintf("%016x", xxhash.Sum64(content))
	hash3 := fmt.Sprintf("%016x", xxhash.Sum64(content))

	if hash1 != hash2 || hash2 != hash3 {
		t.Errorf("Hash inconsistency: %s, %s, %s", hash1, hash2, hash3)
	}
}

// BenchmarkContentHash_xxHash benchmarks the xxHash implementation.
func BenchmarkContentHash_xxHash(b *testing.B) {
	// Typical file content size (10KB)
	content := make([]byte, 10*1024)
	for i := range content {
		content[i] = byte(i % 256)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = fmt.Sprintf("%016x", xxhash.Sum64(content))
	}
}

// BenchmarkCacheHitRate benchmarks cache performance with realistic workload.
func BenchmarkCacheHitRate(b *testing.B) {
	registry := NewRegistry()
	ctx := context.Background()

	// Create a set of common files that get parsed repeatedly
	files := [][]byte{
		[]byte("package main\n\nfunc main() {}\n"),
		[]byte("package test\n\nimport \"testing\"\n"),
		[]byte("package util\n\nfunc helper() string { return \"\" }\n"),
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		// Simulate realistic access pattern with cache hits
		content := files[i%len(files)]
		_, _ = registry.Parse(ctx, "test.go", content)
	}
}

// TestCacheKeyRejectsLengthMismatch ensures a hit with the same hash but a
// different content length is not served.
func TestCacheKeyRejectsLengthMismatch(t *testing.T) {
	r := NewRegistry()
	defer r.Close()
	ctx := context.Background()

	content := []byte("package main\n\nfunc a() {}\n")
	first, err := r.Parse(ctx, "a.go", content)
	if err != nil {
		t.Fatal(err)
	}

	key := fmt.Sprintf("%s:%d:%016x", "go", len(content), xxhash.Sum64(content))
	cached, ok := r.cache.Get(key)
	if !ok {
		t.Fatalf("expected cache key %q to exist", key)
	}
	if cached.Size != len(content) {
		t.Errorf("cached size = %d, want %d", cached.Size, len(content))
	}

	cached.Size++ // simulate a hash collision between different-length inputs
	second, err := r.Parse(ctx, "a.go", content)
	if err != nil {
		t.Fatal(err)
	}
	if second.Tree == first.Tree {
		t.Error("cache served an entry whose length does not match the content")
	}
}

// TestTSXUsesTSXGrammar ensures .tsx and .ts files do not share parsers or cache entries.
func TestTSXUsesTSXGrammar(t *testing.T) {
	r := NewRegistry()
	defer r.Close()
	ctx := context.Background()

	content := []byte("const x = <div className=\"a\">{1}</div>;\n")
	tsxRes, err := r.Parse(ctx, "a.tsx", content)
	if err != nil {
		t.Fatal(err)
	}
	if len(tsxRes.Errors) != 0 {
		t.Errorf("tsx parse reported errors: %+v", tsxRes.Errors)
	}
	if tsxRes.Language != protocol.LangTypeScript {
		t.Errorf("language = %s, want typescript", tsxRes.Language)
	}

	tsRes, err := r.Parse(ctx, "a.ts", content)
	if err != nil {
		t.Fatal(err)
	}
	if len(tsRes.Errors) == 0 {
		t.Error("plain .ts must not accept JSX; cache shared across grammars")
	}
}

// TestCloseWaitsForInFlightParse ensures Close does not free a parser while a
// Parse holds it, and that Parse after Close fails instead of using freed memory.
func TestCloseWaitsForInFlightParse(t *testing.T) {
	r := NewRegistry()
	ctx := context.Background()
	if _, err := r.Parse(ctx, "a.go", []byte("package a\n")); err != nil {
		t.Fatal(err)
	}

	muVal, _ := r.parserMu.LoadOrStore(protocol.LangGo, &sync.Mutex{})
	mu := muVal.(*sync.Mutex)
	mu.Lock() // stands in for an in-flight Parse

	done := make(chan struct{})
	go func() {
		r.Close()
		close(done)
	}()

	select {
	case <-done:
		t.Fatal("Close returned while a parse held the parser")
	case <-time.After(100 * time.Millisecond):
	}

	mu.Unlock()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not finish after the parse released the parser")
	}

	if _, err := r.Parse(ctx, "a.go", []byte("package b\n")); err == nil {
		t.Error("Parse after Close must fail")
	}
}

// TestConcurrentParseAndClose is a race-detector check for Close during Parse.
func TestConcurrentParseAndClose(t *testing.T) {
	r := NewRegistry()
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			src := []byte(fmt.Sprintf("package a\n\nfunc f%d() {}\n", i))
			_, _ = r.Parse(ctx, "a.go", src) // error after Close is expected
		}(i)
	}
	r.Close()
	wg.Wait()
}

// TestEvictedTreeStaysValid guards the decision not to Close evicted trees: callers
// may still hold them, and the binding's finalizer frees them once unreachable.
func TestEvictedTreeStaysValid(t *testing.T) {
	r := NewRegistry()
	defer r.Close()
	ctx := context.Background()

	first, err := r.Parse(ctx, "a.go", []byte("package first\n\nfunc keep() {}\n"))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 150; i++ {
		if _, err := r.Parse(ctx, "a.go", []byte(fmt.Sprintf("package main\n\nfunc t%d() {}\n", i))); err != nil {
			t.Fatal(err)
		}
	}
	if got := first.Tree.RootNode().Type(); got != "source_file" {
		t.Errorf("evicted tree root = %q, want source_file", got)
	}
}
