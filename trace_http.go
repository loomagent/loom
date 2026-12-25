package loom

import (
	"context"
	jsonv2 "encoding/json/v2"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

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
// straight through without a span. A nil base uses [http.DefaultTransport].
func TracingTransport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	switch base.(type) {
	case *tracingTransport, deadlineTransport:
		return base
	}
	return &tracingTransport{base: base, otel: otelhttp.NewTransport(
		headerRecorder{base},
		otelhttp.WithPropagators(propagation.NewCompositeTextMapPropagator()),
		otelhttp.WithFilter(func(r *http.Request) bool { return trace.SpanFromContext(r.Context()).IsRecording() }),
	)}
}

// TracingHTTPClient returns a copy of client whose transport is wrapped with
// TracingTransport. A nil client yields a fresh client with no timeout of its own, the
// same as [http.DefaultClient].
//
// A client Timeout is moved onto each request as a context deadline that lasts until
// the response body is closed, the deadline passes, or a read fails. net/http only
// trusts its own Transport to honour the context; around any other RoundTripper it
// enforces Client.Timeout with a goroutine per request that lingers until the body is
// closed, which a caller that drains but never closes the body would keep for the
// whole timeout. The deadline covers one request rather than a chain of redirects.
func TracingHTTPClient(client *http.Client) *http.Client {
	out := &http.Client{}
	if client != nil {
		copied := *client
		out = &copied
	}
	if timeout := out.Timeout; timeout > 0 {
		out.Timeout = 0
		out.Transport = deadlineTransport{base: TracingTransport(out.Transport), timeout: timeout}
		return out
	}
	out.Transport = TracingTransport(out.Transport)
	return out
}

// deadlineTransport gives every request a deadline of timeout, released when the
// response body is closed or fails.
type deadlineTransport struct {
	base    http.RoundTripper
	timeout time.Duration
}

func (d deadlineTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithTimeout(req.Context(), d.timeout)
	resp, err := d.base.RoundTrip(req.WithContext(ctx))
	if err != nil {
		cancel()
		return resp, err
	}
	resp.Body = &cancelOnCloseBody{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

type cancelOnCloseBody struct {
	io.ReadCloser

	cancel context.CancelFunc
}

func (b *cancelOnCloseBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		b.cancel()
	}
	return n, err
}

func (b *cancelOnCloseBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

// tracingTransport is otelhttp around base; it keeps base to reach its
// CloseIdleConnections, which otelhttp does not forward.
type tracingTransport struct{ base, otel http.RoundTripper }

func (t *tracingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.otel.RoundTrip(req)
}

// CloseIdleConnections lets [http.Client.CloseIdleConnections] reach the base transport.
func (t *tracingTransport) CloseIdleConnections() { closeIdle(t.base) }

// CloseIdleConnections lets [http.Client.CloseIdleConnections] reach the base transport.
func (d deadlineTransport) CloseIdleConnections() { closeIdle(d.base) }

func closeIdle(rt http.RoundTripper) {
	if c, ok := rt.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}

const (
	attrHTTPRequestHeader  = "http.request.header"
	attrHTTPResponseHeader = "http.response.header"
)

// headerRecorder runs inside otelhttp, so the request's context carries the CLIENT span.
type headerRecorder struct{ base http.RoundTripper }

func (h headerRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	span := trace.SpanFromContext(req.Context())
	span.SetAttributes(attribute.String(attrHTTPRequestHeader, HeadersJSON(req.Header)))
	resp, err := h.base.RoundTrip(req)
	if resp != nil {
		span.SetAttributes(attribute.String(attrHTTPResponseHeader, HeadersJSON(resp.Header)))
	}
	return resp, err
}

// HeadersJSON renders h as the JSON object TracingTransport records in
// http.request.header and http.response.header: canonical names, values in order, keys
// sorted, and the API-key headers loom's providers use masked to their first and last
// four characters plus length. Servers can use it to record inbound headers the same way.
func HeadersJSON(h http.Header) string {
	out := make(map[string][]string, len(h))
	for name, values := range h {
		masked := make([]string, len(values))
		for i, v := range values {
			clean := strings.ToValidUTF8(v, "\uFFFD")
			if isAPIKeyHeader(name) {
				masked[i] = maskSecret(clean)
			} else {
				masked[i] = clean
			}
		}
		out[http.CanonicalHeaderKey(strings.ToValidUTF8(name, "\uFFFD"))] = masked
	}
	b, err := jsonv2.Marshal(out, jsonv2.Deterministic(true))
	if err != nil {
		return "{}"
	}
	return string(b)
}

// isAPIKeyHeader reports whether name, compared case-insensitively, is one of the exact
// headers loom's providers put their API key in. Add a header here when a new provider
// sends its key elsewhere.
func isAPIKeyHeader(name string) bool {
	switch strings.ToLower(name) {
	case "authorization": // "Bearer <key>": ark, deepseek, zhipuai, openrouter (openai-go), unifuncs
		return true
	case "x-api-key": // serper
		return true
	default:
		return false
	}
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
