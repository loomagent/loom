// Package web provides provider-neutral web search and document reader tools.
package web

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/loomagent/loom"
)

// ToolNameReader is the default name exposed by the web reader tool.
const ToolNameReader = "web_reader"

// Document metadata keys preserve publication-date provenance when a reader
// can extract more than a normalized timestamp.
const (
	DocumentMetadataPublishedDateText       = "published_date_text"
	DocumentMetadataPublishedDateSource     = "published_date_source"
	DocumentMetadataPublishedDateConfidence = "published_date_confidence"
)

// WebReader fetches and normalizes one web document.
type WebReader interface { //nolint:revive // exported API name; renaming would break importers
	Read(ctx context.Context, request ReadRequest) (Document, error)
}

// ReadRequest describes a provider-independent document read.
type ReadRequest struct {
	URL string
}

// Document is normalized web content. Markdown is the canonical body passed to
// models; providers may attach additional non-secret metadata.
type Document struct {
	URL         string            `json:"url"`
	FinalURL    string            `json:"finalUrl,omitempty"`
	Title       string            `json:"title,omitempty"`
	Markdown    string            `json:"markdown"`
	ContentType string            `json:"contentType,omitempty"`
	PublishedAt *time.Time        `json:"publishedAt,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
}

// DefaultReaderTimeout is the reader tool's per-call limit when
// ReaderToolOptions.Timeout is zero. It is sized for loom's own WebReader,
// providers/unifuncs, at its defaults: up to 4 attempts of 60s each, with at most
// 30s between attempts (a Retry-After is capped there; plain backoff waits 1s,
// 2s, 4s), comes to 330s, and the remaining 30s absorbs the client's
// process-wide request spacing when many reads queue. A WebReader configured
// with fewer retries or a shorter read timeout should set a tighter Timeout.
const DefaultReaderTimeout = 6 * time.Minute

// ReaderToolOptions configures NewReaderTool.
type ReaderToolOptions struct {
	Name        string
	Description string
	// Timeout is the tool's per-call limit; zero uses DefaultReaderTimeout. It must
	// cover the WebReader's own retries, and the WebReader must honor ctx.
	Timeout time.Duration
}

// NewReaderTool exposes WebReader as a Loom tool. It accepts only absolute HTTP(S)
// URLs; network policy, authentication, caching, and persistence remain the
// WebReader implementation's responsibility.
func NewReaderTool(reader WebReader, options ReaderToolOptions) (*loom.Tool, error) {
	if reader == nil {
		return nil, errors.New("web: WebReader is required")
	}
	name := options.Name
	if name == "" {
		name = ToolNameReader
	}
	timeout := options.Timeout
	if timeout < 0 {
		return nil, fmt.Errorf("web: Timeout %s is negative", timeout)
	}
	if timeout == 0 {
		timeout = DefaultReaderTimeout
	}
	description := strings.TrimSpace(options.Description)
	if description == "" {
		description = "Read an HTTP or HTTPS URL and return normalized Markdown content and document metadata."
	}
	urlArg := loom.String("url").
		Required().
		MinLen(1).
		NotBlank().
		Example("https://example.com/article").
		Desc("Absolute HTTP or HTTPS URL to read.")
	contract, err := loom.NewArgsContract(name, urlArg)
	if err != nil {
		return nil, err
	}
	return loom.NewArgsTool(contract, description, timeout, func(ctx context.Context, args loom.Args) (string, error) {
		return read(ctx, reader, strings.TrimSpace(urlArg.Get(args)))
	}, loom.WithBillable()), nil
}

// read checks that rawURL is an absolute HTTP(S) URL, reads it and encodes the
// document as the tool output.
func read(ctx context.Context, reader WebReader, rawURL string) (string, error) {
	parsed, parseRequestURIErr := url.ParseRequestURI(rawURL)
	if parseRequestURIErr != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "", fmt.Errorf("web reader: absolute HTTP(S) URL is required")
	}
	document, parseRequestURIErr := reader.Read(ctx, ReadRequest{URL: rawURL})
	if parseRequestURIErr != nil {
		return "", fmt.Errorf("web reader: %w", parseRequestURIErr)
	}
	if document.URL == "" {
		document.URL = rawURL
	}
	data, parseRequestURIErr := jsonv2.Marshal(document)
	if parseRequestURIErr != nil {
		return "", fmt.Errorf("web reader: marshal document: %w", parseRequestURIErr)
	}
	return string(data), nil
}
