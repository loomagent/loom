package loom

import (
	jsonv2 "encoding/json/v2"
	"net/http"
	"strconv"
	"strings"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// TracingTransport wraps base with OpenTelemetry's otelhttp so that every HTTP request,
// retries included, becomes its own CLIENT span under the span the request's context
// carries, normally the LLM or tool span loom started for the call. The span follows
// the OTel HTTP semantic conventions (method, url.full, status, server address, error
// type) and lasts until the response body is read to the end or closed, so a streamed
// model response is timed in full. loom adds the request and response headers as
// http.request.header and http.response.header.
//
// API keys never leave in clear text: the headers loom's providers send them in keep
// their first and last four characters and their length, so two keys can still be
// told apart. Only those exact header names are masked; every other header, cookies
// included, is recorded as it is.
//
// No trace context is injected into the outgoing request: third-party APIs get no
// traceparent header. A request whose context carries no recording span passes
// straight through without a span. A nil base uses http.DefaultTransport.
func TracingTransport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	if _, ok := base.(*tracingTransport); ok {
		return base
	}
	return &tracingTransport{otelhttp.NewTransport(
		headerRecorder{base},
		otelhttp.WithPropagators(propagation.NewCompositeTextMapPropagator()),
		otelhttp.WithFilter(func(r *http.Request) bool { return trace.SpanFromContext(r.Context()).IsRecording() }),
	)}
}

// TracingHTTPClient returns a copy of client whose transport is wrapped with
// TracingTransport. A nil client yields a fresh client with no timeout of its own, the
// same as http.DefaultClient.
func TracingHTTPClient(client *http.Client) *http.Client {
	out := &http.Client{}
	if client != nil {
		copied := *client
		out = &copied
	}
	out.Transport = TracingTransport(out.Transport)
	return out
}

// tracingTransport marks a transport TracingTransport already wrapped.
type tracingTransport struct{ http.RoundTripper }

const (
	attrHTTPRequestHeader  = "http.request.header"
	attrHTTPResponseHeader = "http.response.header"
)

// headerRecorder runs inside otelhttp, so the request's context carries the CLIENT span.
type headerRecorder struct{ base http.RoundTripper }

func (h headerRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	span := trace.SpanFromContext(req.Context())
	span.SetAttributes(attribute.String(attrHTTPRequestHeader, marshalHeaders(req.Header)))
	resp, err := h.base.RoundTrip(req)
	if resp != nil {
		span.SetAttributes(attribute.String(attrHTTPResponseHeader, marshalHeaders(resp.Header)))
	}
	return resp, err
}

func marshalHeaders(h http.Header) string {
	out := make(map[string][]string, len(h))
	for name, values := range h {
		masked := make([]string, len(values))
		for i, v := range values {
			if apiKeyHeaders[strings.ToLower(name)] {
				masked[i] = maskSecret(v)
			} else {
				masked[i] = v
			}
		}
		out[http.CanonicalHeaderKey(name)] = masked
	}
	b, err := jsonv2.Marshal(out, jsonv2.Deterministic(true))
	if err != nil {
		return "{}"
	}
	return string(b)
}

// apiKeyHeaders lists, lower-cased, the exact headers loom's providers put their API
// key in. Add a header here when a new provider sends its key elsewhere.
var apiKeyHeaders = map[string]bool{
	"authorization": true, // "Bearer <key>": ark, deepseek, zhipuai, openrouter (openai-go), unifuncs
	"x-api-key":     true, // serper
}

// maskSecret keeps an auth scheme such as "Bearer " and the first and last four
// characters of the secret, and records its length, so two keys can be told apart
// without revealing either.
func maskSecret(v string) string {
	scheme := ""
	secret := v
	if i := strings.IndexByte(v, ' '); i > 0 && i < len(v)-1 && !strings.ContainsAny(v[:i], "=;,") {
		scheme, secret = v[:i+1], v[i+1:]
	}
	r := []rune(secret)
	if len(r) <= 8 {
		return scheme + "***(len=" + strconv.Itoa(len(r)) + ")"
	}
	return scheme + string(r[:4]) + "***" + string(r[len(r)-4:]) + "(len=" + strconv.Itoa(len(r)) + ")"
}
