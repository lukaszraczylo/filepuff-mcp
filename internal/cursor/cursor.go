// Package cursor implements opaque pagination cursors for MCP tools.
// A cursor encodes an offset into a result stream plus a query hash so stale
// cursors from different queries fail cleanly.
//
// Encoding: base64url(json({"offset":N,"query_hash":"hex"}))
// The query_hash is a hex-encoded sha256 over the deterministic query params.
package cursor

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	json "github.com/goccy/go-json"
)

const fingerprintBytes = 8

// payload is the JSON structure inside a cursor.
type payload struct {
	QueryHash   string `json:"query_hash"`
	Fingerprint string `json:"fp,omitempty"`
	Offset      int    `json:"offset"`
}

// Encode creates an opaque cursor string from an offset and query hash.
func Encode(offset int, queryHash string) string {
	return EncodeWithFingerprint(offset, queryHash, "")
}

// EncodeWithFingerprint is like Encode and also embeds a fingerprint of the
// result stream, so a later page can detect that the underlying data changed.
func EncodeWithFingerprint(offset int, queryHash, fingerprint string) string {
	p := payload{Offset: offset, QueryHash: queryHash, Fingerprint: fingerprint}
	// Marshalling a struct of two scalar fields (int, string) cannot fail, so the
	// error is intentionally ignored.
	b, _ := json.Marshal(p)
	return base64.RawURLEncoding.EncodeToString(b)
}

// Decode parses a cursor string. Returns offset, queryHash, error.
func Decode(cursor string) (int, string, error) {
	offset, hash, _, err := DecodeWithFingerprint(cursor)
	return offset, hash, err
}

// DecodeWithFingerprint parses a cursor string. Returns offset, queryHash,
// fingerprint, error. A negative offset is rejected.
func DecodeWithFingerprint(cursor string) (int, string, string, error) {
	b, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return 0, "", "", fmt.Errorf("invalid cursor encoding: %w", err)
	}
	var p payload
	if err := json.Unmarshal(b, &p); err != nil {
		return 0, "", "", fmt.Errorf("invalid cursor payload: %w", err)
	}
	if p.Offset < 0 {
		return 0, "", "", fmt.Errorf("invalid cursor offset %d", p.Offset)
	}
	return p.Offset, p.QueryHash, p.Fingerprint, nil
}

// Fingerprint returns a short, order-sensitive digest of items.
func Fingerprint(items []string) string {
	h := sha256.New()
	for _, it := range items {
		h.Write([]byte(it))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil)[:fingerprintBytes])
}

// HashParams computes a deterministic query hash from a set of key=value params.
// Keys are sorted before hashing so order doesn't matter.
func HashParams(params map[string]string) string {
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var sb strings.Builder
	for _, k := range keys {
		sb.WriteString(k)
		sb.WriteByte('=')
		sb.WriteString(params[k])
		sb.WriteByte('\n')
	}

	sum := sha256.Sum256([]byte(sb.String()))
	return hex.EncodeToString(sum[:])
}
