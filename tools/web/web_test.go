package web_test

import (
	"context"
	jsonv2 "encoding/json/v2"
	"slices"
	"strings"
	"testing"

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
	tool, err := web.NewSearchTool(provider, web.SearchToolOptions{Name: "", Description: "", DefaultLimit: 0, MaxLimit: 0})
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
	info, err := tool.Info(t.Context())
	if err != nil || info.Name != web.ToolNameSearch {
		t.Fatalf("tool name = %q, err = %v", info.Name, err)
	}
	var response web.SearchResponse
	if unmarshalErr := jsonv2.Unmarshal([]byte(out), &response); unmarshalErr != nil || len(response.Results) != 1 {
		t.Fatalf("output = %s, err=%v", out, unmarshalErr)
	}
}

func TestSearchToolSchemaComesFromRequestStruct(t *testing.T) {
	t.Parallel()

	tool, err := web.NewSearchTool(&fakeSearcher{request: web.SearchRequest{Query: "", Limit: 0}}, web.SearchToolOptions{DefaultLimit: 3, MaxLimit: 7, Name: "", Description: ""})
	if err != nil {
		t.Fatal(err)
	}
	info, err := tool.Info(t.Context())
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
	tool, err := web.NewReaderTool(provider, web.ReaderToolOptions{Name: "", Description: ""})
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
	info, err := tool.Info(t.Context())
	if err != nil || info.Name != web.ToolNameReader {
		t.Fatalf("tool name = %q, err = %v", info.Name, err)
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

	if _, err := web.NewSearchTool(&fakeSearcher{request: web.SearchRequest{Query: "", Limit: 0}}, web.SearchToolOptions{Name: " web_search", Description: "", DefaultLimit: 0, MaxLimit: 0}); err == nil {
		t.Fatal("search tool accepted a name with leading whitespace")
	}
	if _, err := web.NewReaderTool(&fakeReader{request: web.ReadRequest{URL: ""}}, web.ReaderToolOptions{Name: "web.reader", Description: ""}); err == nil {
		t.Fatal("reader tool accepted a name with punctuation")
	}
}

func TestReaderToolRejectsUnsafeSchemes(t *testing.T) {
	t.Parallel()

	tool, err := web.NewReaderTool(&fakeReader{request: web.ReadRequest{URL: ""}}, web.ReaderToolOptions{Name: "", Description: ""})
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
