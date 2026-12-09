package web_test

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/tools/web"
)

type fakeSearcher struct{ request web.SearchRequest }

func (f *fakeSearcher) Search(_ context.Context, request web.SearchRequest) (web.SearchResponse, error) {
	f.request = request
	return web.SearchResponse{Results: []web.SearchResult{{Title: "Result", URL: "https://example.com", Snippet: "text", Date: "", DateSource: "", Position: 0, PublishedAt: nil, Metadata: nil}}, Metadata: nil}, nil
}

func TestSearchTool(t *testing.T) {
	t.Parallel()

	provider := &fakeSearcher{request: web.SearchRequest{Query: "", Limit: 0}}
	tool, err := web.NewSearchTool(provider, web.SearchToolOptions{Name: "", Description: "", DefaultLimit: 0, MaxLimit: 0, Timeout: 0})
	if err != nil {
		t.Fatal(err)
	}
	out, err := tool.Invoke(t.Context(), `{"query":"loom agents"}`)
	if err != nil {
		t.Fatal(err)
	}
	if provider.request.Query != "loom agents" || provider.request.Limit != 10 {
		t.Fatalf("request = %+v", provider.request)
	}
	info := tool.Info()
	if info.Name != web.ToolNameSearch {
		t.Fatalf("tool name = %q", info.Name)
	}
	var response web.SearchResponse
	if unmarshalErr := jsonv2.Unmarshal([]byte(out), &response); unmarshalErr != nil || len(response.Results) != 1 {
		t.Fatalf("output = %s, err=%v", out, unmarshalErr)
	}
}

func TestSearchToolSchemaComesFromRequestStruct(t *testing.T) {
	t.Parallel()

	tool, err := web.NewSearchTool(&fakeSearcher{request: web.SearchRequest{Query: "", Limit: 0}}, web.SearchToolOptions{DefaultLimit: 3, MaxLimit: 7, Name: "", Description: "", Timeout: 0})
	if err != nil {
		t.Fatal(err)
	}
	info := tool.Info()
	if !slices.Equal(info.Parameters.Required, []string{"query"}) {
		t.Fatalf("required = %v, want [query]", info.Parameters.Required)
	}
	if info.Parameters.Properties["query"].Type != "string" || info.Parameters.Properties["limit"].Type != "integer" {
		t.Fatalf("properties = %+v", info.Parameters.Properties)
	}
	if description := info.Parameters.Properties["limit"].Description; !strings.Contains(description, "default 3, max 7") {
		t.Fatalf("limit description = %q", description)
	}
	if _, invokeErr := tool.Invoke(t.Context(), `{"query":"loom","limit":8}`); invokeErr == nil || !strings.Contains(invokeErr.Error(), `"limit" must be at most 7`) {
		t.Fatalf("out-of-range error = %v", invokeErr)
	}
}

type fakeReader struct{ request web.ReadRequest }

func (f *fakeReader) Read(_ context.Context, request web.ReadRequest) (web.Document, error) {
	f.request = request
	return web.Document{Title: "Page", Markdown: "# Page", URL: "", FinalURL: "", ContentType: "", PublishedAt: nil, Metadata: nil}, nil
}

func TestReaderTool(t *testing.T) {
	t.Parallel()

	provider := &fakeReader{request: web.ReadRequest{URL: ""}}
	tool, err := web.NewReaderTool(provider, web.ReaderToolOptions{Name: "", Description: "", Timeout: 0})
	if err != nil {
		t.Fatal(err)
	}
	out, err := tool.Invoke(t.Context(), `{"url":"https://example.com/page"}`)
	if err != nil {
		t.Fatal(err)
	}
	if provider.request.URL != "https://example.com/page" {
		t.Fatalf("request = %+v", provider.request)
	}
	info := tool.Info()
	if info.Name != web.ToolNameReader {
		t.Fatalf("tool name = %q", info.Name)
	}
	var document web.Document
	if unmarshalErr := jsonv2.Unmarshal([]byte(out), &document); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	if document.URL != provider.request.URL || document.Markdown != "# Page" {
		t.Fatalf("document = %+v", document)
	}
}

func TestWebToolRejectsInvalidConfiguredNames(t *testing.T) {
	t.Parallel()

	if _, err := web.NewSearchTool(&fakeSearcher{request: web.SearchRequest{Query: "", Limit: 0}}, web.SearchToolOptions{Name: " web_search", Description: "", DefaultLimit: 0, MaxLimit: 0, Timeout: 0}); err == nil {
		t.Fatal("search tool accepted a name with leading whitespace")
	}
	if _, err := web.NewReaderTool(&fakeReader{request: web.ReadRequest{URL: ""}}, web.ReaderToolOptions{Name: "web.reader", Description: "", Timeout: 0}); err == nil {
		t.Fatal("reader tool accepted a name with punctuation")
	}
}

func TestReaderToolRejectsUnsafeSchemes(t *testing.T) {
	t.Parallel()

	tool, err := web.NewReaderTool(&fakeReader{request: web.ReadRequest{URL: ""}}, web.ReaderToolOptions{Name: "", Description: "", Timeout: 0})
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"/relative", "file:///etc/passwd", "javascript:alert(1)"} {
		if _, invokeErr := tool.Invoke(t.Context(), `{"url":"`+raw+`"}`); invokeErr == nil {
			t.Fatalf("expected %q to fail", raw)
		}
	}
}

func TestSearchResultOmitsZeroPosition(t *testing.T) {
	t.Parallel()

	got, err := jsonv2.Marshal(web.SearchResult{URL: "https://example.com", Title: "", Snippet: "", Date: "", DateSource: "", Position: 0, PublishedAt: nil, Metadata: nil})
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"url":"https://example.com"}` {
		t.Fatalf("got %s", got)
	}
}

// stuckSearcher and stuckReader block until their context ends, like a provider
// that stops answering mid-request.
type stuckSearcher struct{}

func (stuckSearcher) Search(ctx context.Context, _ web.SearchRequest) (web.SearchResponse, error) {
	<-ctx.Done()
	return web.SearchResponse{Results: nil, Metadata: nil}, ctx.Err()
}

type stuckReader struct{}

func (stuckReader) Read(ctx context.Context, _ web.ReadRequest) (web.Document, error) {
	<-ctx.Done()
	return web.Document{URL: "", FinalURL: "", Title: "", Markdown: "", ContentType: "", PublishedAt: nil, Metadata: nil}, ctx.Err()
}

func TestWebToolsUseTheirDefaultTimeouts(t *testing.T) {
	t.Parallel()

	search, err := web.NewSearchTool(stuckSearcher{}, web.SearchToolOptions{Name: "", Description: "", DefaultLimit: 0, MaxLimit: 0, Timeout: 0})
	if err != nil {
		t.Fatal(err)
	}
	reader, err := web.NewReaderTool(stuckReader{}, web.ReaderToolOptions{Name: "", Description: "", Timeout: 0})
	if err != nil {
		t.Fatal(err)
	}
	if search.Timeout() != web.DefaultSearchTimeout || reader.Timeout() != web.DefaultReaderTimeout {
		t.Fatalf("timeouts = %s/%s, want the defaults", search.Timeout(), reader.Timeout())
	}
}

func TestWebToolsStopAStuckProviderAtTheConfiguredTimeout(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		search, err := web.NewSearchTool(stuckSearcher{}, web.SearchToolOptions{Name: "", Description: "", DefaultLimit: 0, MaxLimit: 0, Timeout: 20 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		reader, err := web.NewReaderTool(stuckReader{}, web.ReaderToolOptions{Name: "", Description: "", Timeout: 40 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name string
			call func() error
			want time.Duration
		}{
			{name: "search", want: 20 * time.Second, call: func() error {
				_, invokeErr := search.Invoke(t.Context(), `{"query":"loom"}`)
				return invokeErr
			}},
			{name: "reader", want: 40 * time.Second, call: func() error {
				_, invokeErr := reader.Invoke(t.Context(), `{"url":"https://example.com"}`)
				return invokeErr
			}},
		} {
			started := time.Now()
			callErr := tc.call()
			if elapsed := time.Since(started); elapsed != tc.want || !errors.Is(callErr, loom.ErrToolTimeout) {
				t.Fatalf("%s: returned %v after %s, want a tool timeout after %s", tc.name, callErr, elapsed, tc.want)
			}
		}
	})
}

func TestWebToolsRejectNegativeTimeouts(t *testing.T) {
	t.Parallel()

	if _, err := web.NewSearchTool(stuckSearcher{}, web.SearchToolOptions{Name: "", Description: "", DefaultLimit: 0, MaxLimit: 0, Timeout: -time.Second}); err == nil {
		t.Fatal("search tool accepted a negative timeout")
	}
	if _, err := web.NewReaderTool(stuckReader{}, web.ReaderToolOptions{Name: "", Description: "", Timeout: -time.Second}); err == nil {
		t.Fatal("reader tool accepted a negative timeout")
	}
}
