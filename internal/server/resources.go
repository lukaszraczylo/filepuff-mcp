package server

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"

	xxhash "github.com/cespare/xxhash/v2"
	"github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"
)

// helpResources maps a tool name to its help content constant.
var helpResources = map[string]string{
	"file_read":   helpFileRead,
	"file_search": helpFileSearch,
	"ast_query":   helpASTQuery,
	"lsp_query":   helpLSPQuery,
	"edit_apply":  helpEditApply,
}

// registerResources registers one filepuff://help/<tool> resource per tool.
// Each resource returns Markdown-formatted flag docs and examples.
func (s *Server) registerResources() {
	for toolName, content := range helpResources {
		uri := "filepuff://help/" + toolName
		name := "help/" + toolName
		description := "Flag documentation and examples for the " + toolName + " tool."
		captured := content // capture for closure

		s.mcp.AddResource(
			mcp.NewResource(uri, name,
				mcp.WithResourceDescription(description),
				mcp.WithMIMEType("text/markdown"),
			),
			func(_ context.Context, _ mcp.ReadResourceRequest) ([]mcp.ResourceContents, error) {
				return []mcp.ResourceContents{
					mcp.TextResourceContents{
						URI:      uri,
						MIMEType: "text/markdown",
						Text:     captured,
					},
				}, nil
			},
		)
	}
}

// readHelpResource is a convenience handler that can be used directly when a
// single resource handler is needed. It is kept exported for testability.
func readHelpResource(uri string) mcpserver.ResourceHandlerFunc {
	return func(_ context.Context, _ mcp.ReadResourceRequest) ([]mcp.ResourceContents, error) {
		// Extract tool name from filepuff://help/<tool>
		const prefix = "filepuff://help/"
		if len(uri) <= len(prefix) {
			return nil, fmt.Errorf("invalid help URI: %s", uri)
		}
		toolName := uri[len(prefix):]
		content, ok := helpResources[toolName]
		if !ok {
			return nil, fmt.Errorf("no help content for tool: %s", toolName)
		}
		return []mcp.ResourceContents{
			mcp.TextResourceContents{
				URI:      uri,
				MIMEType: "text/markdown",
				Text:     content,
			},
		}, nil
	}
}

// registerReadResource registers the filepuff://read/{+path} resource template.
// The handler re-reads the file, validates the etag query param if provided,
// and returns the raw file content (no line-number formatting).
//
// URI format: filepuff://read/<absolute-path>?etag=<etag>
// The etag param is optional. If supplied and the file has changed, the handler
// returns an error so the caller re-runs file_read to get a fresh ResourceLink.
func (s *Server) registerReadResource() {
	const uriTemplate = "filepuff://read/{+path}"

	s.mcp.AddResourceTemplate(
		mcp.NewResourceTemplate(uriTemplate, "file-read",
			mcp.WithTemplateDescription("Raw content of a file previously read via file_read. "+
				"Fetch when file_read returns a ResourceLink instead of inlining content. "+
				"URI: filepuff://read/<path>?etag=<etag>"),
		),
		func(ctx context.Context, req mcp.ReadResourceRequest) ([]mcp.ResourceContents, error) {
			return s.handleReadResource(ctx, req)
		},
	)
}

// handleReadResource is the resource handler for filepuff://read/{+path} URIs.
// The path part is percent-encoded; the etag query is optional.
func (s *Server) handleReadResource(ctx context.Context, req mcp.ReadResourceRequest) ([]mcp.ResourceContents, error) {
	rawURI := req.Params.URI
	if !strings.HasPrefix(rawURI, readResourceScheme) {
		return nil, fmt.Errorf("invalid read resource URI: %s", rawURI)
	}
	rest := rawURI[len(readResourceScheme):]

	rawPath, rawQuery, hasQuery := strings.Cut(rest, "?")
	var expectedEtag string
	if hasQuery {
		qs, err := url.ParseQuery(rawQuery)
		if err != nil {
			return nil, fmt.Errorf("invalid read resource query: %w", err)
		}
		expectedEtag = qs.Get("etag")
	}

	filePath, err := url.PathUnescape(rawPath)
	if err != nil {
		return nil, fmt.Errorf("invalid read resource path: %w", err)
	}
	if filePath == "" {
		return nil, fmt.Errorf("read resource URI missing path")
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("request cancelled: %w", err)
	}

	content, err := s.loadFileForRead(filePath, true)
	if err != nil {
		return nil, err
	}

	if expectedEtag != "" {
		fullHash := fmt.Sprintf("%016x", xxhash.Sum64(content))
		if !etagMatches(expectedEtag, fullHash) {
			return nil, fmt.Errorf("file changed since ResourceLink was issued (expected etag %s, got %s); re-run file_read to get fresh content", expectedEtag, fullHash[:etagLen])
		}
	}

	mimeType := detectMIMEType(filePath)
	if hasNUL(content) || !utf8.Valid(content) {
		return []mcp.ResourceContents{
			mcp.BlobResourceContents{
				URI:      rawURI,
				MIMEType: "application/octet-stream",
				Blob:     base64.StdEncoding.EncodeToString(content),
			},
		}, nil
	}
	return []mcp.ResourceContents{
		mcp.TextResourceContents{
			URI:      rawURI,
			MIMEType: mimeType,
			Text:     string(content),
		},
	}, nil
}
