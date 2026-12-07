package web

import (
	"context"
	jsonv2 "encoding/json/v2"
	"slices"
	"strings"
	"testing"
)

type fakeSearcher struct{ request SearchRequest }

func (f *fakeSearcher) Search(_ context.Context, request SearchRequest) (SearchResponse, error) {
	f.request = request
	return SearchResponse{Results: []SearchResult{{Title: "Result", URL: "https://example.com", Snippet: "text"}}}, nil
}

func TestSearchTool(t *testing.T) {
	provider := &fakeSearcher{}
	tool, err := NewSearchTool(provider, SearchToolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	out, err := tool.Invoke(context.Background(), `{"query":"loom agents"}`)
	if err != nil {
		t.Fatal(err)
	}
	if provider.request.Query != "loom agents" || provider.request.Limit != 10 {
		t.Fatalf("request = %+v", provider.request)
	}
	info, err := tool.Info(context.Background())
	if err != nil || info.Name != ToolNameSearch {
		t.Fatalf("tool name = %q, err = %v", info.Name, err)
	}
	var response SearchResponse
	if err := jsonv2.Unmarshal([]byte(out), &response); err != nil || len(response.Results) != 1 {
		t.Fatalf("output = %s, err=%v", out, err)
	}
}

func TestSearchToolSchemaComesFromRequestStruct(t *testing.T) {
	tool, err := NewSearchTool(&fakeSearcher{}, SearchToolOptions{DefaultLimit: 3, MaxLimit: 7})
	if err != nil {
		t.Fatal(err)
	}
	info, err := tool.Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(info.Parameters.Required, []string{"query"}) {
		t.Fatalf("required = %v, want [query]", info.Parameters.Required)
	}
	if info.Parameters.Properties["query"].Type != "string" || info.Parameters.Properties["limit"].Type != "integer" {
		t.Fatalf("properties = %+v", info.Parameters.Properties)
	}
	if description := info.Parameters.Properties["limit"].Description; !strings.Contains(description, "default 3, max 7") {
		t.Fatalf("limit description = %q", description)
	}
	if _, err := tool.Invoke(context.Background(), `{"query":"loom","limit":8}`); err == nil || !strings.Contains(err.Error(), `"limit" must be at most 7`) {
		t.Fatalf("out-of-range error = %v", err)
	}
}

type fakeReader struct{ request ReadRequest }

func (f *fakeReader) Read(_ context.Context, request ReadRequest) (Document, error) {
	f.request = request
	return Document{Title: "Page", Markdown: "# Page"}, nil
}

func TestReaderTool(t *testing.T) {
	provider := &fakeReader{}
	tool, err := NewReaderTool(provider, ReaderToolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	out, err := tool.Invoke(context.Background(), `{"url":"https://example.com/page"}`)
	if err != nil {
		t.Fatal(err)
	}
	if provider.request.URL != "https://example.com/page" {
		t.Fatalf("request = %+v", provider.request)
	}
	info, err := tool.Info(context.Background())
	if err != nil || info.Name != ToolNameReader {
		t.Fatalf("tool name = %q, err = %v", info.Name, err)
	}
	var document Document
	if err := jsonv2.Unmarshal([]byte(out), &document); err != nil {
		t.Fatal(err)
	}
	if document.URL != provider.request.URL || document.Markdown != "# Page" {
		t.Fatalf("document = %+v", document)
	}
}

func TestWebToolRejectsInvalidConfiguredNames(t *testing.T) {
	if _, err := NewSearchTool(&fakeSearcher{}, SearchToolOptions{Name: " web_search"}); err == nil {
		t.Fatal("search tool accepted a name with leading whitespace")
	}
	if _, err := NewReaderTool(&fakeReader{}, ReaderToolOptions{Name: "web.reader"}); err == nil {
		t.Fatal("reader tool accepted a name with punctuation")
	}
}

func TestReaderToolRejectsUnsafeSchemes(t *testing.T) {
	tool, err := NewReaderTool(&fakeReader{}, ReaderToolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"/relative", "file:///etc/passwd", "javascript:alert(1)"} {
		if _, err := tool.Invoke(context.Background(), `{"url":"`+raw+`"}`); err == nil {
			t.Fatalf("expected %q to fail", raw)
		}
	}
}

func TestSearchResultOmitsZeroPosition(t *testing.T) {
	got, err := jsonv2.Marshal(SearchResult{URL: "https://example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"url":"https://example.com"}` {
		t.Fatalf("got %s", got)
	}
}
