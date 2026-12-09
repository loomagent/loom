// Package sourceregistrytest provides a reusable conformance suite for
// sourceregistry.Store implementations.
//
// The suite reports a contract violation by failing the test it runs in, and its own
// failure paths — a Factory returning nothing, a Store returning the wrong number of
// results — are therefore reached by running it against a Store that is already broken,
// not by a test of its own. They are deliberately left uncovered.
package sourceregistrytest

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/loomagent/loom/sourceregistry"
)

// Factory returns a fresh Store for one subtest. Implementations may register
// cleanup through t.Cleanup. Each call must return an independent logical
// store; sharing an external database is fine because the suite also uses
// unique namespaces.
type Factory func(t *testing.T) sourceregistry.Store

// TestStore runs the complete Store contract. Call it from an implementation's
// own test package:
//
//	func TestStoreContract(t *testing.T) {
//		sourceregistrytest.TestStore(t, func(t *testing.T) sourceregistry.Store {
//			return newTestStore(t)
//		})
//	}
func TestStore(t *testing.T, factory Factory) {
	t.Helper()
	if factory == nil {
		t.Fatal("sourceregistrytest: Factory is required")
	}

	sequence := new(atomic.Uint64)
	t.Run("empty", checkEmptyBatch(factory, sequence))
	t.Run("batch_order_and_contiguous_sequences", checkBatchOrder(factory, sequence))
	t.Run("deduplicate_and_merge", checkDeduplicateAndMerge(factory, sequence))
	t.Run("namespace_isolation", checkNamespaceIsolation(factory, sequence))
	t.Run("returned_values_do_not_alias_storage", checkReturnedValuesDoNotAlias(factory, sequence))
	t.Run("canceled_context_has_no_effect", checkCanceledContext(factory, sequence))
	t.Run("concurrent_disjoint_batches", checkConcurrentDisjointBatches(factory, sequence))
	t.Run("concurrent_same_source", checkConcurrentSameSource(factory, sequence))
}

// checkEmptyBatch checks that an empty batch returns a non-nil empty slice and stores nothing.
func checkEmptyBatch(factory Factory, sequence *atomic.Uint64) func(*testing.T) {
	return func(t *testing.T) {
		store := requireStore(t, factory)
		namespace := uniqueNamespace(t, sequence)
		results, err := store.EnsureBatch(t.Context(), namespace, []sourceregistry.Candidate{})
		if err != nil {
			t.Fatalf("EnsureBatch(empty): %v", err)
		}
		if results == nil || len(results) != 0 {
			t.Fatalf("EnsureBatch(empty) = %#v, want non-nil empty slice", results)
		}
		if count := countSources(t, store, namespace); count != 0 {
			t.Fatalf("Count = %d, want 0", count)
		}
	}
}

// checkBatchOrder checks that a batch keeps candidate order, assigns contiguous sequences and leaves candidates unmodified.
func checkBatchOrder(factory Factory, sequence *atomic.Uint64) func(*testing.T) {
	return func(t *testing.T) {
		store := requireStore(t, factory)
		namespace := uniqueNamespace(t, sequence)
		candidates := candidates("a", "b", "c")
		original := cloneCandidates(candidates)
		results := ensure(t, store, namespace, candidates)
		if !reflect.DeepEqual(candidates, original) {
			t.Fatalf("Store mutated candidates:\n got=%+v\nwant=%+v", candidates, original)
		}
		for i, result := range results {
			wantSeq := uint64(i + 1)
			if result.Source.Seq != wantSeq || result.Source.URL != candidates[i].Key || !result.Created {
				t.Fatalf("result[%d] = %+v, want seq=%d key=%q created", i, result, wantSeq, candidates[i].Key)
			}
		}
		if count := countSources(t, store, namespace); count != 3 {
			t.Fatalf("Count = %d, want 3", count)
		}
	}
}

// checkDeduplicateAndMerge checks that a repeated key keeps its sequence and merges the later input.
func checkDeduplicateAndMerge(factory Factory, sequence *atomic.Uint64) func(*testing.T) {
	return func(t *testing.T) {
		store := requireStore(t, factory)
		namespace := uniqueNamespace(t, sequence)
		first := candidate("same", sourceregistry.Input{Title: "original", SearchDate: sourceregistry.DateEvidence{Text: "old", Source: "first"}, URL: "", OriginalURL: "", Origin: "", Snippet: "", PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false})
		created := ensure(t, store, namespace, []sourceregistry.Candidate{first})[0]
		upgrade := candidate("same", sourceregistry.Input{Title: "replacement", Summary: "summary", HasContent: true, URL: "", OriginalURL: "", Origin: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}})
		updated := ensure(t, store, namespace, []sourceregistry.Candidate{upgrade})[0]
		if created.Source.Seq != updated.Source.Seq || updated.Created {
			t.Fatalf("created=%+v updated=%+v", created, updated)
		}
		if updated.Source.Title != "original" || updated.Source.Summary != "summary" || !updated.Source.HasContent {
			t.Fatalf("merged source = %+v", updated.Source)
		}
		if count := countSources(t, store, namespace); count != 1 {
			t.Fatalf("Count = %d, want 1", count)
		}
	}
}

// checkNamespaceIsolation checks that each namespace numbers its sources independently.
func checkNamespaceIsolation(factory Factory, sequence *atomic.Uint64) func(*testing.T) {
	return func(t *testing.T) {
		store := requireStore(t, factory)
		left, right := uniqueNamespace(t, sequence)+"/left", uniqueNamespace(t, sequence)+"/right"
		leftResult := ensure(t, store, left, candidates("source"))[0]
		rightResult := ensure(t, store, right, candidates("source"))[0]
		if leftResult.Source.Seq != 1 || rightResult.Source.Seq != 1 || !leftResult.Created || !rightResult.Created {
			t.Fatalf("left=%+v right=%+v", leftResult, rightResult)
		}
	}
}

// checkReturnedValuesDoNotAlias checks that mutating a returned Source leaves stored state unchanged.
func checkReturnedValuesDoNotAlias(factory Factory, sequence *atomic.Uint64) func(*testing.T) {
	return func(t *testing.T) {
		store := requireStore(t, factory)
		namespace := uniqueNamespace(t, sequence)
		at := time.Date(2025, 5, 30, 0, 0, 0, 0, time.UTC)
		item := candidate("copy", sourceregistry.Input{PublishedDate: sourceregistry.PublishedDate{At: &at, Source: "reader", Text: "", Confidence: ""}, URL: "", OriginalURL: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false})
		first := ensure(t, store, namespace, []sourceregistry.Candidate{item})
		first[0].Source.PublishedDate.At = nil
		second := ensure(t, store, namespace, []sourceregistry.Candidate{item})
		if second[0].Source.PublishedDate.At == nil {
			t.Fatal("mutating returned Source changed stored state")
		}
	}
}

// checkCanceledContext checks that a canceled context fails the call without committing anything.
func checkCanceledContext(factory Factory, sequence *atomic.Uint64) func(*testing.T) {
	return func(t *testing.T) {
		store := requireStore(t, factory)
		namespace := uniqueNamespace(t, sequence)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := store.EnsureBatch(ctx, namespace, candidates("canceled"))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("EnsureBatch error = %v, want context.Canceled", err)
		}
		if count := countSources(t, store, namespace); count != 0 {
			t.Fatalf("canceled call committed %d sources", count)
		}
	}
}

// checkConcurrentDisjointBatches checks that concurrent batches of different sources receive contiguous sequences.
func checkConcurrentDisjointBatches(factory Factory, sequence *atomic.Uint64) func(*testing.T) {
	return func(t *testing.T) {
		store := requireStore(t, factory)
		namespace := uniqueNamespace(t, sequence)
		registry := requireRegistry(t, namespace, store)
		const workers = 32
		var wg sync.WaitGroup
		seqs := make(chan uint64, workers)
		errs := make(chan error, workers)
		for i := range workers {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				refs, err := registry.EnsureBatch(t.Context(), []sourceregistry.Input{{URL: fmt.Sprintf("https://contract.example/%d", i), OriginalURL: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false}})
				if err == nil {
					seqs <- refs[0].Seq
				}
				errs <- err
			}(i)
		}
		wg.Wait()
		close(seqs)
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("concurrent EnsureBatch: %v", err)
			}
		}
		got := make([]uint64, 0, workers)
		for seq := range seqs {
			got = append(got, seq)
		}
		slices.Sort(got)
		for i, seq := range got {
			if seq != uint64(i+1) {
				t.Fatalf("sequences = %v, want contiguous 1..%d", got, workers)
			}
		}
	}
}

// checkConcurrentSameSource checks that concurrent batches of the same source create it exactly once.
func checkConcurrentSameSource(factory Factory, sequence *atomic.Uint64) func(*testing.T) {
	return func(t *testing.T) {
		store := requireStore(t, factory)
		namespace := uniqueNamespace(t, sequence)
		registry := requireRegistry(t, namespace, store)
		const workers = 32
		var wg sync.WaitGroup
		refs := make(chan sourceregistry.Ref, workers)
		errs := make(chan error, workers)
		for range workers {
			wg.Go(func() {
				got, err := registry.EnsureBatch(t.Context(), []sourceregistry.Input{{URL: "https://contract.example/same", OriginalURL: "", Origin: "", Title: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false}})
				if err == nil {
					refs <- got[0]
				}
				errs <- err
			})
		}
		wg.Wait()
		close(refs)
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("concurrent EnsureBatch: %v", err)
			}
		}
		if created := firstSourceCreatedCount(t, refs); created != 1 {
			t.Fatalf("Created count = %d, want 1", created)
		}
		if count := countSources(t, store, namespace); count != 1 {
			t.Fatalf("Count = %d, want 1", count)
		}
	}
}

// firstSourceCreatedCount fails unless every ref names the first source, and
// returns how many refs report that they created it.
func firstSourceCreatedCount(t *testing.T, refs <-chan sourceregistry.Ref) int {
	t.Helper()
	created := 0
	for ref := range refs {
		if ref.Seq != 1 {
			t.Fatalf("Ref.Seq = %d, want 1", ref.Seq)
		}
		if ref.Created {
			created++
		}
	}
	return created
}

func requireStore(t *testing.T, factory Factory) sourceregistry.Store {
	t.Helper()
	store := factory(t)
	if store == nil {
		t.Fatal("sourceregistrytest: Factory returned nil Store")
	}
	return store
}

func requireRegistry(t *testing.T, namespace string, store sourceregistry.Store) *sourceregistry.Registry {
	t.Helper()
	registry, err := sourceregistry.New(namespace, store, sourceregistry.WithConflictRetries(10))
	if err != nil {
		t.Fatal(err)
	}
	return registry
}

func uniqueNamespace(t *testing.T, sequence *atomic.Uint64) string {
	t.Helper()
	return fmt.Sprintf("loom-store-contract/%d/%d/%s", time.Now().UnixNano(), sequence.Add(1), t.Name())
}

func candidate(name string, input sourceregistry.Input) sourceregistry.Candidate {
	key := "https://contract.example/" + name
	input.URL = key
	return sourceregistry.Candidate{Key: key, Input: input}
}

func candidates(names ...string) []sourceregistry.Candidate {
	out := make([]sourceregistry.Candidate, len(names))
	for i, name := range names {
		out[i] = candidate(name, sourceregistry.Input{Title: name, URL: "", OriginalURL: "", Origin: "", Snippet: "", SearchDate: sourceregistry.DateEvidence{Text: "", Source: ""}, PublishedDate: sourceregistry.PublishedDate{At: nil, Text: "", Source: "", Confidence: ""}, Summary: "", Tier: "", Discovery: sourceregistry.Discovery{TurnIndex: 0, Tool: "", Phase: "", Round: 0}, HasContent: false})
	}
	return out
}

func cloneCandidates(values []sourceregistry.Candidate) []sourceregistry.Candidate {
	out := make([]sourceregistry.Candidate, len(values))
	copy(out, values)
	for i := range out {
		if at := out[i].Input.PublishedDate.At; at != nil {
			copyAt := *at
			out[i].Input.PublishedDate.At = &copyAt
		}
	}
	return out
}

func ensure(t *testing.T, store sourceregistry.Store, namespace string, values []sourceregistry.Candidate) []sourceregistry.StoredRef {
	t.Helper()
	results, err := store.EnsureBatch(t.Context(), namespace, values)
	if err != nil {
		t.Fatalf("EnsureBatch: %v", err)
	}
	if len(results) != len(values) {
		t.Fatalf("EnsureBatch returned %d results for %d candidates", len(results), len(values))
	}
	return results
}

func countSources(t *testing.T, store sourceregistry.Store, namespace string) uint64 {
	t.Helper()
	count, err := store.Count(t.Context(), namespace)
	if err != nil {
		t.Fatalf("Count: %v", err)
	}
	return count
}
