package loom

import (
	jsonv2 "encoding/json/v2"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// TracingTransport wraps base so that every HTTP exchange is recorded on the span the
// request's context carries, normally the LLM or tool span loom started for the call.
// Each attempt, retries included, becomes one "http.exchange" span event with the
// method, the URL, the status, the duration, and the request and response headers. The
// last exchange is also copied onto the span's attributes for easy filtering.
//
// API keys never leave in clear text. The headers model and tool providers carry them
// in (Authorization, Proxy-Authorization, Api-Key, X-Api-Key, X-Goog-Api-Key) and the
// query parameters key, api_key and apikey keep their first and last four characters
// and their length, so two keys can still be told apart. Names are matched exactly;
// every other header, cookies included, is recorded as it is.
//
// A nil base uses http.DefaultTransport. A request whose context carries no recording
// span passes straight through.
func TracingTransport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	if _, ok := base.(*tracingTransport); ok {
		return base
	}
	return &tracingTransport{base: base}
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

type tracingTransport struct{ base http.RoundTripper }

const (
	attrHTTPMethod         = "http.request.method"
	attrHTTPURL            = "url.full"
	attrHTTPStatus         = "http.response.status_code"
	attrHTTPRequestHeader  = "http.request.header"
	attrHTTPResponseHeader = "http.response.header"
	attrHTTPDurationMS     = "http.duration_ms"
)

func (t *tracingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	span := trace.SpanFromContext(req.Context())
	if !span.IsRecording() {
		return t.base.RoundTrip(req)
	}
	started := time.Now()
	resp, err := t.base.RoundTrip(req)
	attrs := []attribute.KeyValue{
		attribute.String(attrHTTPMethod, req.Method),
		attribute.String(attrHTTPURL, redactURL(req.URL)),
		attribute.String(attrHTTPRequestHeader, marshalHeaders(req.Header)),
		attribute.Int64(attrHTTPDurationMS, time.Since(started).Milliseconds()),
	}
	if resp != nil {
		attrs = append(attrs,
			attribute.Int(attrHTTPStatus, resp.StatusCode),
			attribute.String(attrHTTPResponseHeader, marshalHeaders(resp.Header)),
		)
	}
	if err != nil {
		attrs = append(attrs, attribute.String(attrErrorMessage, err.Error()))
	}
	span.AddEvent("http.exchange", trace.WithAttributes(attrs...))
	span.SetAttributes(attrs...)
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

func redactURL(u *url.URL) string {
	if u == nil {
		return ""
	}
	c := *u
	if c.User != nil {
		c.User = url.User(c.User.Username())
	}
	if c.RawQuery != "" {
		q := c.Query()
		keys := make([]string, 0, len(q))
		for k := range q {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(q))
		for _, k := range keys {
			for _, v := range q[k] {
				if apiKeyParams[strings.ToLower(k)] {
					v = maskSecret(v)
				}
				parts = append(parts, url.QueryEscape(k)+"="+url.QueryEscape(v))
			}
		}
		c.RawQuery = strings.Join(parts, "&")
	}
	return c.String()
}

// apiKeyHeaders lists, lower-cased, the headers that carry API keys: the same set
// openai-go redacts in its debug log, minus cookies, plus Google's x-goog-api-key.
var apiKeyHeaders = map[string]bool{
	"authorization":       true,
	"proxy-authorization": true,
	"api-key":             true,
	"x-api-key":           true,
	"x-goog-api-key":      true,
}

// apiKeyParams lists, lower-cased, the query parameters that carry API keys.
var apiKeyParams = map[string]bool{
	"key":     true,
	"api_key": true,
	"apikey":  true,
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
