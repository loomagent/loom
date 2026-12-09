package web

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/loomagent/loom"
)

// ToolNameSearch is the default name exposed by the web search tool.
const ToolNameSearch = "web_search"

// Search-result metadata keys preserve provider hints without coupling callers
// to a concrete search SDK.
const (
	SearchMetadataDate       = "date"
	SearchMetadataDateSource = "date_source"
	SearchMetadataPosition   = "position"
	MetadataProvider         = "provider"
)

// WebSearcher performs provider-specific web searches behind a stable interface.
type WebSearcher interface { //nolint:revive // exported API name; renaming would break importers
	Search(ctx context.Context, request SearchRequest) (SearchResponse, error)
}

// SearchRequest describes a search independent of any provider SDK.
type SearchRequest struct {
	Query string
	Limit int
}

// SearchResponse contains normalized search results.
type SearchResponse struct {
	Results  []SearchResult    `json:"results"`
	Metadata map[string]string `json:"metadata,omitempty"`
}

// SearchResult is one normalized result.
type SearchResult struct {
	Title       string            `json:"title,omitempty"`
	URL         string            `json:"url"`
	Snippet     string            `json:"snippet,omitempty"`
	Date        string            `json:"date,omitempty"`
	DateSource  string            `json:"dateSource,omitempty"`
	Position    int               `json:"position,omitzero"`
	PublishedAt *time.Time        `json:"publishedAt,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
}

// DefaultSearchTimeout is the search tool's per-call limit when
// SearchToolOptions.Timeout is zero. It is sized for loom's own WebSearcher,
// providers/serper, whose worst case is a single attempt bounded by its 30s HTTP
// client timeout (it does not retry); the extra 15s lets serper's own, more
// specific error surface first. A WebSearcher that retries sets a Timeout that
// covers its whole retry schedule.
const DefaultSearchTimeout = 45 * time.Second

// SearchToolOptions configures NewSearchTool.
type SearchToolOptions struct {
	Name         string
	Description  string
	DefaultLimit int
	MaxLimit     int
	// Timeout is the tool's per-call limit; zero uses DefaultSearchTimeout. It must
	// cover the WebSearcher's own retries, and the WebSearcher must honor ctx.
	Timeout time.Duration
}

// NewSearchTool exposes WebSearcher as a Loom tool.
func NewSearchTool(searcher WebSearcher, options SearchToolOptions) (*loom.Tool, error) {
	if searcher == nil {
		return nil, errors.New("web: WebSearcher is required")
	}
	name := options.Name
	if name == "" {
		name = ToolNameSearch
	}
	defaultLimit := options.DefaultLimit
	if defaultLimit <= 0 {
		defaultLimit = 10
	}
	maxLimit := options.MaxLimit
	if maxLimit <= 0 {
		maxLimit = 20
	}
	timeout := options.Timeout
	if timeout < 0 {
		return nil, fmt.Errorf("web: Timeout %s is negative", timeout)
	}
	if timeout == 0 {
		timeout = DefaultSearchTimeout
	}
	if defaultLimit > maxLimit {
		return nil, fmt.Errorf("web: DefaultLimit %d exceeds MaxLimit %d", defaultLimit, maxLimit)
	}
	description := strings.TrimSpace(options.Description)
	if description == "" {
		description = "Search the web for current information and return normalized results with titles, URLs, snippets, and publication dates when available."
	}
	query := loom.String("query").
		Required().
		MinLen(1).
		NotBlank().
		Example("latest Go agent runtime research").
		Desc("Search query.")
	limit := loom.Uint("limit").
		Max(uint64(maxLimit)).
		Desc(fmt.Sprintf("Maximum results to return (default %d, max %d). Zero uses the tool's configured default.", defaultLimit, maxLimit))
	contract, err := loom.NewArgsContract(name, query, limit)
	if err != nil {
		return nil, err
	}
	return loom.NewArgsTool(contract, description, timeout, func(ctx context.Context, args loom.Args) (string, error) {
		queryText := strings.TrimSpace(query.Get(args))
		limitValue := int(limit.Get(args)) //nolint:gosec // the contract caps limit at maxLimit, an int
		if limitValue == 0 {
			limitValue = defaultLimit
		}
		return search(ctx, searcher, SearchRequest{Query: queryText, Limit: limitValue})
	}, loom.WithBillable()), nil
}

// search runs one search and encodes the response as the tool output.
func search(ctx context.Context, searcher WebSearcher, request SearchRequest) (string, error) {
	response, searchErr := searcher.Search(ctx, request)
	if searchErr != nil {
		return "", fmt.Errorf("web search: %w", searchErr)
	}
	data, searchErr := jsonv2.Marshal(response)
	if searchErr != nil {
		return "", fmt.Errorf("web search: marshal response: %w", searchErr)
	}
	return string(data), nil
}
