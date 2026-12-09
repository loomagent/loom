package sourceregistry_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/loomagent/loom/sourceregistry"
)

func TestEnsureBatchDeduplicatesPreservesOrderAndMerges(t *testing.T) {
	t.Parallel()

	store := sourceregistry.NewMemoryStore()
	registry := mustRegistry(t, "conversation-1", store)
	date := time.Date(2025, 5, 30, 0, 0, 0, 0, time.UTC)
	refs, err := registry.EnsureBatch(t.Context(), []sourceregistry.Input{
		{URL: "https://EXAMPLE.com/a#top", Title: "First", SearchDate: sourceregistry.DateEvidence{Text: "May 30", Source: "search"}, OriginalURL: "", Origin: "", Snippet: "", PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false},
		{URL: "", Title: "ignored", OriginalURL: "", Origin: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false},
		{URL: "https://other.example/b", Title: "Second", OriginalURL: "", Origin: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false},
		{URL: "https://example.com/a", Snippet: "merged", PublishedDate: sourceregistry.PublishedDate{At: &date, Source: "reader", Text: "", Confidence: ""}, HasContent: true, OriginalURL: "", Origin: "", Title: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 4 || refs[0].Seq != 1 || refs[1].Seq != 0 || refs[2].Seq != 2 || refs[3].Seq != 1 {
		t.Fatalf("refs = %+v", refs)
	}
	if !refs[0].Created || refs[3].Created {
		t.Fatalf("Created double counted: %+v", refs)
	}
	sources, err := store.Sources(t.Context(), registry.Namespace())
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != 2 || sources[0].Title != "First" || sources[0].Snippet != "merged" || !sources[0].HasContent {
		t.Fatalf("sources = %+v", sources)
	}
	if sources[0].SearchDate.Source != "search" || sources[0].PublishedDate.Source != "reader" || sources[0].OriginalURL != "https://EXAMPLE.com/a#top" {
		t.Fatalf("source provenance = %+v", sources[0])
	}
}

func TestEnsureBatchUpgradesExistingWithoutReallocation(t *testing.T) {
	t.Parallel()

	store := sourceregistry.NewMemoryStore()
	registry := mustRegistry(t, "conversation", store)
	first, err := registry.EnsureBatch(t.Context(), []sourceregistry.Input{{URL: "https://example.com/a", Title: "original", OriginalURL: "", Origin: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false}})
	if err != nil {
		t.Fatal(err)
	}
	second, err := registry.EnsureBatch(t.Context(), []sourceregistry.Input{{URL: "https://example.com/a#fragment", Title: "replacement", Summary: "summary", HasContent: true, OriginalURL: "", Origin: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}}})
	if err != nil {
		t.Fatal(err)
	}
	if first[0].Seq != second[0].Seq || second[0].Created {
		t.Fatalf("refs first=%+v second=%+v", first, second)
	}
	sources, _ := store.Sources(t.Context(), "conversation")
	if sources[0].Title != "original" || sources[0].Summary != "summary" {
		t.Fatalf("merge = %+v", sources[0])
	}
}

func TestMemoryStoreConcurrentAllocation(t *testing.T) {
	t.Parallel()

	store := sourceregistry.NewMemoryStore()
	registry := mustRegistry(t, "concurrent", store)
	const count = 100
	var wg sync.WaitGroup
	errs := make(chan error, count)
	for i := range count {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := registry.EnsureBatch(t.Context(), []sourceregistry.Input{{URL: fmt.Sprintf("https://example.com/%d", i), OriginalURL: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false}})
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	sources, err := store.Sources(t.Context(), "concurrent")
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != count {
		t.Fatalf("sources=%d", len(sources))
	}
	for i, source := range sources {
		if source.Seq != uint64(i+1) {
			t.Fatalf("sequence gap at %d: %+v", i, source)
		}
	}
}

func TestMemoryStoreConcurrentDuplicate(t *testing.T) {
	t.Parallel()

	store := sourceregistry.NewMemoryStore()
	registry := mustRegistry(t, "same", store)
	const workers = 50
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Go(func() {
			refs, err := registry.EnsureBatch(t.Context(), []sourceregistry.Input{{URL: "https://example.com/same", OriginalURL: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false}})
			if err == nil && refs[0].Seq != 1 {
				err = fmt.Errorf("seq=%d", refs[0].Seq)
			}
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	count, err := registry.Count(t.Context())
	if err != nil || count != 1 {
		t.Fatalf("count=%d err=%v", count, err)
	}
}

func TestMemoryStoreReturnsDeepCopies(t *testing.T) {
	t.Parallel()

	store := sourceregistry.NewMemoryStore()
	registry := mustRegistry(t, "copy", store)
	at := time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC)
	_, err := registry.EnsureBatch(t.Context(), []sourceregistry.Input{{URL: "https://example.com", PublishedDate: sourceregistry.PublishedDate{At: &at, Text: "", Source: "", Confidence: ""}, OriginalURL: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false}})
	if err != nil {
		t.Fatal(err)
	}
	first, _ := store.Sources(t.Context(), "copy")
	first[0].PublishedDate.At = nil
	second, _ := store.Sources(t.Context(), "copy")
	if second[0].PublishedDate.At == nil {
		t.Fatal("stored pointer aliased returned snapshot")
	}
}

func TestCanceledContextDoesNotMutate(t *testing.T) {
	t.Parallel()

	store := sourceregistry.NewMemoryStore()
	registry := mustRegistry(t, "cancel", store)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := registry.EnsureBatch(ctx, []sourceregistry.Input{{URL: "https://example.com", OriginalURL: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("error=%v", err)
	}
	count, _ := registry.Count(t.Context())
	if count != 0 {
		t.Fatalf("count=%d", count)
	}
}

func TestNamespacesHaveIndependentSequences(t *testing.T) {
	t.Parallel()

	store := sourceregistry.NewMemoryStore()
	a := mustRegistry(t, "a", store)
	b := mustRegistry(t, "b", store)
	ra, _ := a.EnsureBatch(t.Context(), []sourceregistry.Input{{URL: "https://a.example", OriginalURL: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false}})
	rb, _ := b.EnsureBatch(t.Context(), []sourceregistry.Input{{URL: "https://b.example", OriginalURL: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false}})
	if ra[0].Seq != 1 || rb[0].Seq != 1 {
		t.Fatalf("a=%+v b=%+v", ra, rb)
	}
}

func TestInvalidBatchHasNoEffects(t *testing.T) {
	t.Parallel()

	store := sourceregistry.NewMemoryStore()
	registry := mustRegistry(t, "atomic", store)
	_, err := registry.EnsureBatch(t.Context(), []sourceregistry.Input{{URL: "https://ok.example", OriginalURL: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false}, {URL: "relative", OriginalURL: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false}})
	if !errors.Is(err, sourceregistry.ErrInvalidURL) {
		t.Fatalf("error=%v", err)
	}
	count, _ := registry.Count(t.Context())
	if count != 0 {
		t.Fatalf("count=%d", count)
	}
	_, err = store.EnsureBatch(t.Context(), "atomic", []sourceregistry.Candidate{{Key: "a", Input: sourceregistry.Input{URL: "a", OriginalURL: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false}}, {Key: "", Input: sourceregistry.Input{URL: "", OriginalURL: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false}}})
	if !errors.Is(err, sourceregistry.ErrInvalidStore) {
		t.Fatalf("store error=%v", err)
	}
	count, _ = registry.Count(t.Context())
	if count != 0 {
		t.Fatalf("store partially committed, count=%d", count)
	}
}

type conflictStore struct {
	calls    atomic.Int32
	delegate *sourceregistry.MemoryStore
}

func (s *conflictStore) EnsureBatch(ctx context.Context, namespace string, values []sourceregistry.Candidate) ([]sourceregistry.StoredRef, error) {
	if s.calls.Add(1) < 3 {
		return nil, sourceregistry.ErrConflict
	}
	return s.delegate.EnsureBatch(ctx, namespace, values)
}
func (s *conflictStore) Count(ctx context.Context, namespace string) (uint64, error) {
	return s.delegate.Count(ctx, namespace)
}

func TestRegistryRetriesUncommittedConflicts(t *testing.T) {
	t.Parallel()

	store := &conflictStore{delegate: sourceregistry.NewMemoryStore(), calls: atomic.Int32{}}
	registry := mustRegistry(t, "retry", store)
	refs, err := registry.EnsureBatch(t.Context(), []sourceregistry.Input{{URL: "https://example.com", OriginalURL: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false}})
	if err != nil || refs[0].Seq != 1 || store.calls.Load() != 3 {
		t.Fatalf("refs=%+v calls=%d err=%v", refs, store.calls.Load(), err)
	}
}

func TestContextHelpers(t *testing.T) {
	t.Parallel()

	registry := mustRegistry(t, "ctx", sourceregistry.NewMemoryStore())
	ctx := sourceregistry.WithContext(t.Context(), registry)
	if sourceregistry.FromContext(ctx) != registry || sourceregistry.FromContext(t.Context()) != nil {
		t.Fatal("context registry mismatch")
	}
}

func mustRegistry(t *testing.T, namespace string, store sourceregistry.Store) *sourceregistry.Registry {
	t.Helper()
	registry, err := sourceregistry.New(namespace, store)
	if err != nil {
		t.Fatal(err)
	}
	return registry
}

// countingStore delegates to a real store and can refuse the first attempts, which is how a
// concurrent registration looks from the losing side.
type countingStore struct {
	delegate  sourceregistry.Store
	conflicts int
	calls     int
}

func (s *countingStore) EnsureBatch(ctx context.Context, namespace string, candidates []sourceregistry.Candidate) ([]sourceregistry.StoredRef, error) {
	s.calls++
	if s.calls <= s.conflicts {
		return nil, sourceregistry.ErrConflict
	}
	return s.delegate.EnsureBatch(ctx, namespace, candidates)
}

func (s *countingStore) Count(ctx context.Context, namespace string) (uint64, error) {
	return s.delegate.Count(ctx, namespace)
}

// The conflict budget is a knob, so both ends of it have to behave: no retries fails
// immediately, and more retries get through more conflicts.
func TestWithConflictRetriesControlsTheAttempts(t *testing.T) {
	t.Parallel()

	for _, testCase := range []struct {
		retries   int
		conflicts int
		wantErr   bool
		wantCalls int
	}{
		{retries: 0, conflicts: 1, wantErr: true, wantCalls: 1},
		{retries: 2, conflicts: 2, wantCalls: 3, wantErr: false},
		{retries: 2, conflicts: 3, wantErr: true, wantCalls: 3},
		{retries: 4, conflicts: 4, wantCalls: 5, wantErr: false},
	} {
		store := &countingStore{delegate: sourceregistry.NewMemoryStore(), conflicts: testCase.conflicts, calls: 0}
		registry, err := sourceregistry.New("retries", store, sourceregistry.WithConflictRetries(testCase.retries))
		if err != nil {
			t.Fatal(err)
		}
		refs, err := registry.EnsureBatch(t.Context(), []sourceregistry.Input{{URL: "https://example.com", OriginalURL: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false}})
		if testCase.wantErr {
			if !errors.Is(err, sourceregistry.ErrConflict) {
				t.Fatalf("retries=%d conflicts=%d err=%v", testCase.retries, testCase.conflicts, err)
			}
		} else if err != nil || len(refs) != 1 || refs[0].Seq != 1 {
			t.Fatalf("retries=%d conflicts=%d refs=%+v err=%v", testCase.retries, testCase.conflicts, refs, err)
		}
		if store.calls != testCase.wantCalls {
			t.Errorf("retries=%d conflicts=%d calls=%d, want %d", testCase.retries, testCase.conflicts, store.calls, testCase.wantCalls)
		}
	}
}

// A caller with its own idea of a canonical URL replaces the conservative default, and two
// spellings it considers equal then share one reference.
func TestWithNormalizerReplacesTheKey(t *testing.T) {
	t.Parallel()

	stripTracking := func(raw string) (string, error) {
		if before, _, found := strings.Cut(raw, "?"); found {
			return before, nil
		}
		return raw, nil
	}
	registry, err := sourceregistry.New("custom", sourceregistry.NewMemoryStore(), sourceregistry.WithNormalizer(stripTracking))
	if err != nil {
		t.Fatal(err)
	}
	refs, err := registry.EnsureBatch(t.Context(), []sourceregistry.Input{
		{URL: "https://example.com/report?utm_source=a", OriginalURL: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false},
		{URL: "https://example.com/report?utm_source=b", OriginalURL: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 2 || refs[0].Seq != refs[1].Seq {
		t.Fatalf("refs = %+v", refs)
	}

	// A nil normalizer leaves the default in place rather than removing deduplication.
	registry, err = sourceregistry.New("nil-normalizer", sourceregistry.NewMemoryStore(), sourceregistry.WithNormalizer(nil))
	if err != nil {
		t.Fatal(err)
	}
	refs, err = registry.EnsureBatch(t.Context(), []sourceregistry.Input{
		{URL: "https://example.com/report?a=1", OriginalURL: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false},
		{URL: "https://example.com/report?a=1", OriginalURL: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false},
	})
	if err != nil || refs[0].Seq != refs[1].Seq {
		t.Fatalf("refs = %+v err = %v", refs, err)
	}
}

// A normalizer is caller-supplied, so its failures are reported with the input that caused
// them rather than as a broken batch.
func TestNormalizerFailuresAreReportedPerInput(t *testing.T) {
	t.Parallel()

	failing := func(string) (string, error) { return "", errors.New("no key for you") }
	registry, err := sourceregistry.New("failing", sourceregistry.NewMemoryStore(), sourceregistry.WithNormalizer(failing))
	if err != nil {
		t.Fatal(err)
	}
	_, err = registry.EnsureBatch(t.Context(), []sourceregistry.Input{{URL: "https://example.com", OriginalURL: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false}, {URL: "https://example.org", OriginalURL: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false}})
	if err == nil || !strings.Contains(err.Error(), "input 0: no key for you") {
		t.Fatalf("error = %v", err)
	}

	empty := func(string) (string, error) { return "   ", nil }
	registry, err = sourceregistry.New("empty", sourceregistry.NewMemoryStore(), sourceregistry.WithNormalizer(empty))
	if err != nil {
		t.Fatal(err)
	}
	_, err = registry.EnsureBatch(t.Context(), []sourceregistry.Input{{URL: "https://example.com", OriginalURL: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false}})
	if !errors.Is(err, sourceregistry.ErrInvalidURL) {
		t.Fatalf("error = %v", err)
	}
}

func TestNewValidatesItsArguments(t *testing.T) {
	t.Parallel()

	if _, err := sourceregistry.New("", sourceregistry.NewMemoryStore()); err == nil || !strings.Contains(err.Error(), "namespace is required") {
		t.Fatalf("error = %v", err)
	}
	if _, err := sourceregistry.New("   ", sourceregistry.NewMemoryStore()); err == nil {
		t.Fatal("a blank namespace must be refused")
	}
	if _, err := sourceregistry.New("ns", nil); err == nil || !strings.Contains(err.Error(), "Store is required") {
		t.Fatalf("error = %v", err)
	}
	// A nil option is skipped, and the namespace is trimmed.
	registry, err := sourceregistry.New("  spaced  ", sourceregistry.NewMemoryStore(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if registry.Namespace() != "spaced" {
		t.Fatalf("Namespace() = %q", registry.Namespace())
	}
}

// Accessors on an uninitialized registry report rather than panic, because a nil registry
// is what a caller has before it constructs one.
func TestUninitializedRegistry(t *testing.T) {
	t.Parallel()

	var registry *sourceregistry.Registry
	if registry.Namespace() != "" {
		t.Fatalf("Namespace() = %q", registry.Namespace())
	}
	if _, err := registry.Count(t.Context()); err == nil {
		t.Fatal("Count must report an uninitialized registry")
	}
	if _, err := registry.EnsureBatch(t.Context(), []sourceregistry.Input{{URL: "https://example.com", OriginalURL: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false}}); err == nil {
		t.Fatal("EnsureBatch must report an uninitialized registry")
	}
}

// Blank inputs carry no source, so they come back as empty references instead of failing
// the batch or being sent to the Store.
func TestEnsureBatchSkipsBlankInputs(t *testing.T) {
	t.Parallel()

	store := &countingStore{delegate: sourceregistry.NewMemoryStore(), conflicts: 0, calls: 0}
	registry, err := sourceregistry.New("blank", store)
	if err != nil {
		t.Fatal(err)
	}
	refs, err := registry.EnsureBatch(t.Context(), []sourceregistry.Input{{URL: "   ", OriginalURL: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false}, {URL: "https://example.com", OriginalURL: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false}, {URL: "", OriginalURL: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false}})
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 3 || refs[0] != (sourceregistry.Ref{Seq: 0, ID: "", Created: false}) || refs[2] != (sourceregistry.Ref{Seq: 0, ID: "", Created: false}) || refs[1].Seq != 1 {
		t.Fatalf("refs = %+v", refs)
	}

	if ensureBatchRefs, ensureErr := registry.EnsureBatch(t.Context(), []sourceregistry.Input{{URL: "", OriginalURL: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false}}); ensureErr != nil || len(ensureBatchRefs) != 1 || ensureBatchRefs[0] != (sourceregistry.Ref{Seq: 0, ID: "", Created: false}) {
		t.Fatalf("refs = %+v err = %v", ensureBatchRefs, ensureErr)
	}
	if ensureBatchRefs, ensureErr := registry.EnsureBatch(t.Context(), nil); ensureErr != nil || len(ensureBatchRefs) != 0 {
		t.Fatalf("refs = %+v err = %v", ensureBatchRefs, ensureErr)
	}
}

// A cancelation that lands while the registry is backing off from a conflict ends the
// batch with the context's error rather than another attempt.
func TestConflictRetryStopsOnCancelation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	store := &cancelOnConflictStore{delegate: sourceregistry.NewMemoryStore(), cancel: cancel, calls: 0}
	registry, err := sourceregistry.New("cancel", store, sourceregistry.WithConflictRetries(5))
	if err != nil {
		t.Fatal(err)
	}
	if _, ensureBatchErr := registry.EnsureBatch(ctx, []sourceregistry.Input{{URL: "https://example.com", OriginalURL: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false}}); !errors.Is(ensureBatchErr, context.Canceled) {
		t.Fatalf("error = %v", ensureBatchErr)
	}
	if store.calls != 1 {
		t.Fatalf("calls = %d, want the batch to stop after the first conflict", store.calls)
	}
}

type cancelOnConflictStore struct {
	delegate sourceregistry.Store
	cancel   context.CancelFunc
	calls    int
}

func (s *cancelOnConflictStore) EnsureBatch(_ context.Context, _ string, _ []sourceregistry.Candidate) ([]sourceregistry.StoredRef, error) {
	s.calls++
	// The cancelation arrives from outside while this attempt is failing.
	s.cancel()
	return nil, sourceregistry.ErrConflict
}

func (s *cancelOnConflictStore) Count(ctx context.Context, namespace string) (uint64, error) {
	return s.delegate.Count(ctx, namespace)
}
