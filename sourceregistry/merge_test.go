package sourceregistry_test

import (
	"testing"

	"github.com/loomagent/loom/sourceregistry"
)

func TestMergeSourceRepairsContentPathAndKeepsEvidenceAtomic(t *testing.T) {
	t.Parallel()

	existing := sourceregistry.Source{Seq: 7, URL: "https://example.com", HasContent: true, SearchDate: sourceregistry.DateEvidence{Text: "old", Source: "old-source"}, OriginalURL: "", Domain: "", Origin: "", Title: "", Snippet: "", PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}}
	got, changed := sourceregistry.MergeSource(existing, sourceregistry.Candidate{Key: existing.URL, Input: sourceregistry.Input{SearchDate: sourceregistry.DateEvidence{Text: "new", Source: "new-source"}, URL: "", OriginalURL: "", Origin: "", Title: "", Snippet: "", PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false}})
	if !changed || !got.HasContent {
		t.Fatalf("merge=%+v changed=%v", got, changed)
	}
	if got.SearchDate.Text != "old" || got.SearchDate.Source != "old-source" {
		t.Fatalf("evidence mixed: %+v", got.SearchDate)
	}
}
