package modelfactory_test

import (
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/loomagent/loom"
	"github.com/loomagent/loom/modelfactory"
)

func TestModelInfoSurvivesFactoryAndPhysicalRetries(t *testing.T) {
	t.Parallel()

	for _, provider := range []modelfactory.Provider{modelfactory.ProviderArk, modelfactory.ProviderDeepSeek, modelfactory.ProviderOpenRouter, modelfactory.ProviderZhipuAI} {
		for _, streaming := range []bool{false, true} {
			t.Run(string(provider)+map[bool]string{false: "/chat", true: "/stream"}[streaming], func(t *testing.T) {
				t.Parallel()

				synctest.Test(t, func(t *testing.T) {
					assertModelInfoSurvivesRetries(t, provider, streaming)
				})
			})
		}
	}
}

func assertModelInfoSurvivesRetries(t *testing.T, provider modelfactory.Provider, streaming bool) {
	t.Helper()
	var requests atomic.Int64
	server := httptest.NewTestServer(t, modelInfoRetryHandler(t, streaming, &requests))
	ref := loom.ModelRef{InstanceID: "instance-A", SnapshotID: "snapshot-A"}
	limiter := &recordingLimiter{acquired: nil, finished: nil}
	policy := &loom.RetryConfig{MaxRetries: 1, InitialBackoff: time.Nanosecond, MaxBackoff: time.Nanosecond, AttemptMeta: loom.AttemptMeta{ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "wrong-input", SnapshotID: ""}, Provider: "", RequestModel: ""}, QuotaKey: "", QuotaLabel: "", Model: ""}, Mode: "", RateLimitMaxElapsed: 0, PerCallTimeout: 0, AttemptLimiter: nil}
	cfg := modelfactory.Config{Provider: provider, Ref: ref, APIKey: "fixture-key", Model: "alias", BaseURL: "https://example.com", HTTPClient: server.Client(), Retry: policy, AttemptLimiter: limiter, QuotaKey: "private-quota", Capabilities: nil, RequestHeaders: nil, QuotaLabel: ""}
	loader := &stubLoader{cfg: cfg, err: nil, gotID: ""}
	model, err := (modelfactory.Factory{Loader: loader}).Build(t.Context(), "host-config-key")
	if err != nil {
		t.Fatal(err)
	}
	want := loom.ModelInfo{Ref: ref, Provider: string(provider), RequestModel: "alias"}
	cfg.Ref.SnapshotID = "new-config"
	returned := loom.DescribeModel(model)
	returned.Ref.SnapshotID = "edited-return"
	if loom.DescribeModel(model) != want {
		t.Fatal("construction metadata was mutable")
	}
	req := loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("hello")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil}
	if streaming {
		assertModelInfoStream(t, model, req)
	} else {
		assertModelInfoChat(t, model, req)
	}
	assertModelInfoAttempts(t, &requests, limiter, want)
	if policy.AttemptMeta.ModelInfo.Ref.InstanceID != "wrong-input" {
		t.Fatal("construction mutated caller retry policy")
	}
	t.Logf("attempts=2 target=%+v response=provider-revision", want)
}

// modelInfoRetryHandler fails the first physical attempt and answers the next one.
func modelInfoRetryHandler(t *testing.T, streaming bool, requests *atomic.Int64) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !checkModelInfoRequest(t, r) {
			return
		}
		if requests.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"message":"retry fixture"}}`)
			return
		}
		writeModelInfoSuccess(w, streaming)
	})
}

// checkModelInfoRequest validates one physical request body; it reports false when the handler must stop.
func checkModelInfoRequest(t *testing.T, r *http.Request) bool {
	t.Helper()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		t.Error(err)
		return false
	}
	if strings.Contains(string(body), "instance-A") || strings.Contains(string(body), "snapshot-A") {
		t.Error("host identity leaked to provider")
	}
	var sent map[string]any
	if unmarshalErr := jsonv2.Unmarshal(body, &sent); unmarshalErr != nil {
		t.Error(unmarshalErr)
		return false
	}
	if sent["model"] != "alias" {
		t.Errorf("request target=%v", sent["model"])
	}
	return true
}

func writeModelInfoSuccess(w http.ResponseWriter, streaming bool) {
	if streaming {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"model\":\"provider-revision\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"model":"provider-revision","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
}

func assertModelInfoStream(t *testing.T, model loom.ChatModel, req loom.ChatRequest) {
	t.Helper()
	stream, streamErr := model.Stream(t.Context(), req)
	if streamErr != nil {
		t.Fatal(streamErr)
	}
	defer stream.Close()
	var text strings.Builder
	for {
		chunk, recvErr := stream.Recv()
		if chunk != nil {
			text.WriteString(chunk.ContentDelta)
		}
		if errors.Is(recvErr, io.EOF) {
			break
		}
		if recvErr != nil {
			t.Fatal(recvErr)
		}
	}
	if text.String() != "ok" {
		t.Fatalf("stream content changed: %q", text.String())
	}
	if closeErr := stream.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
}

func assertModelInfoChat(t *testing.T, model loom.ChatModel, req loom.ChatRequest) {
	t.Helper()
	resp, chatErr := model.Chat(t.Context(), req)
	if chatErr != nil {
		t.Fatal(chatErr)
	}
	if resp.Content != "ok" || resp.Model != "provider-revision" {
		t.Fatalf("response changed: %+v", resp)
	}
}

func assertModelInfoAttempts(t *testing.T, requests *atomic.Int64, limiter *recordingLimiter, want loom.ModelInfo) {
	t.Helper()
	if requests.Load() != 2 || len(limiter.acquired) != 2 || len(limiter.finished) != 2 {
		t.Fatalf("retry/admission semantics changed: requests=%d acquired=%d finished=%d", requests.Load(), len(limiter.acquired), len(limiter.finished))
	}
	for _, meta := range limiter.acquired {
		if meta.ModelInfo != want || meta.QuotaKey != "private-quota" {
			t.Fatalf("physical attempt attributed incorrectly: %+v", meta)
		}
	}
	if limiter.finished[0].Success || !limiter.finished[1].Success {
		t.Fatalf("attempt outcomes changed: %+v", limiter.finished)
	}
}

func TestModelInfoUsesResolvedDefaultButNeverInfersHostRef(t *testing.T) {
	t.Parallel()

	model, err := modelfactory.Build(modelfactory.Config{Provider: modelfactory.ProviderDeepSeek, APIKey: "fixture-key", Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Model: "", BaseURL: "", Retry: nil, Capabilities: nil, HTTPClient: nil, RequestHeaders: nil, AttemptLimiter: nil, QuotaKey: "", QuotaLabel: ""})
	if err != nil {
		t.Fatal(err)
	}
	got := loom.DescribeModel(model)
	if got.Ref != (loom.ModelRef{InstanceID: "", SnapshotID: ""}) || got.RequestModel != "deepseek-v4-flash" || got.Provider != "deepseek" {
		t.Fatalf("default target wrong: %+v", got)
	}
}

func TestModelInfoDisabledRetriesAdmitOnlyOnePhysicalRequest(t *testing.T) {
	t.Parallel()

	for _, streaming := range []bool{false, true} {
		t.Run(map[bool]string{false: "chat", true: "stream"}[streaming], func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				var requests atomic.Int64
				server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					requests.Add(1)
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = io.WriteString(w, `{"error":{"message":"down"}}`)
				}))
				limiter := &recordingLimiter{acquired: nil, finished: nil}
				model, err := modelfactory.Build(modelfactory.Config{Provider: modelfactory.ProviderArk, Ref: loom.ModelRef{InstanceID: "account:alias", SnapshotID: "snapshot"}, APIKey: "fixture", Model: "alias", BaseURL: "https://example.com", HTTPClient: server.Client(), Retry: &loom.RetryConfig{Mode: loom.RetryModeDisabled, MaxRetries: 0, RateLimitMaxElapsed: 0, InitialBackoff: 0, MaxBackoff: 0, PerCallTimeout: 0, AttemptLimiter: nil, AttemptMeta: loom.AttemptMeta{ModelInfo: loom.ModelInfo{Ref: loom.ModelRef{InstanceID: "", SnapshotID: ""}, Provider: "", RequestModel: ""}, QuotaKey: "", QuotaLabel: "", Model: ""}}, AttemptLimiter: limiter, QuotaKey: "quota", Capabilities: nil, RequestHeaders: nil, QuotaLabel: ""})
				if err != nil {
					t.Fatal(err)
				}
				req := loom.ChatRequest{Messages: []loom.Message{{Role: loom.RoleUser, Parts: []loom.ContentPart{loom.TextPart("question")}, ReasoningContent: "", ToolCalls: nil, ReasoningDetails: nil, Name: "", ToolCallID: ""}}, Reasoning: loom.Reasoning{Mode: loom.ReasoningModeDisabled, Effort: ""}, Tools: nil, ToolChoice: nil, Temperature: nil, TopP: nil, MaxTokens: nil, Stop: nil, ResponseFormat: "", StructuredOutput: nil}
				if streaming {
					_, err = model.Stream(t.Context(), req)
				} else {
					_, err = model.Chat(t.Context(), req)
				}
				if err == nil || requests.Load() != 1 || len(limiter.acquired) != 1 || len(limiter.finished) != 1 || limiter.finished[0].Success {
					t.Fatalf("disabled retry bypassed admission: err=%v requests=%d acquired=%d finished=%d", err, requests.Load(), len(limiter.acquired), len(limiter.finished))
				}
				if limiter.acquired[0].ModelInfo != loom.DescribeModel(model) {
					t.Fatal("failed request lost its model binding")
				}
			})
		})
	}
}
