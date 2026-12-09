package sourceregistry_test

import (
	jsonv2 "encoding/json/v2"
	"reflect"
	"testing"
	"time"

	"github.com/loomagent/loom/sourceregistry"
)

func TestJSONZeroValueOmission(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		value any
		want  string
	}{
		{
			name:  "source_minimal",
			value: sourceregistry.Source{Seq: 1, URL: "https://example.com", OriginalURL: "", Domain: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false},
			want:  `{"seq":1,"url":"https://example.com"}`,
		},
		{
			name:  "input_minimal",
			value: sourceregistry.Input{URL: "https://example.com", OriginalURL: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false},
			want:  `{"url":"https://example.com"}`,
		},
		{
			name:  "discovery_preserves_zero_turn_index_omits_zero_round",
			value: sourceregistry.Discovery{Tool: "web_search", TurnIndex: 0, Phase: "", Round: 0},
			want:  `{"turn_index":0,"tool":"web_search"}`,
		},
		{
			name:  "ref_zero_fields_omitted",
			value: sourceregistry.Ref{ID: "S1", Seq: 0, Created: false},
			want:  `{"id":"S1"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := jsonv2.Marshal(tc.value)
			if err != nil {
				t.Fatalf("jsonv2.Marshal(%s): %v", tc.name, err)
			}
			if string(got) != tc.want {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
		})
	}
}

func TestJSONPopulatedRoundTrip(t *testing.T) {
	t.Parallel()

	publishedAt := time.Date(2026, 12, 5, 0, 30, 0, 0, time.UTC)

	wantSource := sourceregistry.Source{
		Seq:         3,
		URL:         "https://example.com/article",
		OriginalURL: "https://example.com/article?utm_source=test",
		Domain:      "example.com",
		Origin:      sourceregistry.OriginWebReader,
		Title:       "Example",
		Snippet:     "Snippet",
		SearchDate: sourceregistry.DateEvidence{
			Text:   "2026-12-04",
			Source: "serper",
		},
		PublishedDate: sourceregistry.PublishedDate{
			At:         &publishedAt,
			Text:       "2026-12-05",
			Source:     "meta",
			Confidence: "high",
		},
		Summary: "Summary",
		Tier:    "primary",
		Discovery: sourceregistry.Discovery{
			TurnIndex: 2,
			Tool:      "web_search",
			Phase:     "research",
			Round:     1,
		},
		HasContent: true,
	}

	rawSource, err := jsonv2.Marshal(wantSource)
	if err != nil {
		t.Fatalf("Marshal Source: %v", err)
	}
	var gotSource sourceregistry.Source
	if unmarshalErr := jsonv2.Unmarshal(rawSource, &gotSource); unmarshalErr != nil {
		t.Fatalf("Unmarshal Source: %v", unmarshalErr)
	}
	if !reflect.DeepEqual(gotSource, wantSource) {
		t.Fatalf("Source round-trip mismatch:\ngot:  %+v\nwant: %+v", gotSource, wantSource)
	}

	wantInput := sourceregistry.Input{
		URL:           wantSource.URL,
		OriginalURL:   wantSource.OriginalURL,
		Origin:        wantSource.Origin,
		Title:         wantSource.Title,
		Snippet:       wantSource.Snippet,
		SearchDate:    wantSource.SearchDate,
		PublishedDate: wantSource.PublishedDate,
		Summary:       wantSource.Summary,
		Tier:          wantSource.Tier,
		Discovery:     wantSource.Discovery,
		HasContent:    true,
	}
	rawInput, err := jsonv2.Marshal(wantInput)
	if err != nil {
		t.Fatalf("Marshal Input: %v", err)
	}
	var gotInput sourceregistry.Input
	if unmarshalErr := jsonv2.Unmarshal(rawInput, &gotInput); unmarshalErr != nil {
		t.Fatalf("Unmarshal Input: %v", unmarshalErr)
	}
	if !reflect.DeepEqual(gotInput, wantInput) {
		t.Fatalf("Input round-trip mismatch:\ngot:  %+v\nwant: %+v", gotInput, wantInput)
	}

	wantRef := sourceregistry.Ref{Seq: 3, ID: "S3", Created: true}
	rawRef, err := jsonv2.Marshal(wantRef)
	if err != nil {
		t.Fatalf("Marshal Ref: %v", err)
	}
	var gotRef sourceregistry.Ref
	if unmarshalErr := jsonv2.Unmarshal(rawRef, &gotRef); unmarshalErr != nil {
		t.Fatalf("Unmarshal Ref: %v", unmarshalErr)
	}
	if gotRef != wantRef {
		t.Fatalf("Ref round-trip mismatch: got %+v, want %+v", gotRef, wantRef)
	}
}
