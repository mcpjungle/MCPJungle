package calllog

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
)

type ctxKey int

const (
	requestMetaCtxKey ctxKey = iota
	callKindCtxKey
)

// RequestMeta carries inbound HTTP and MCP protocol metadata extracted at the gateway edge.
type RequestMeta struct {
	ClientName    string
	ClientVersion string
	ClientIP      string
	RemoteAddr    string
	ForwardedFor  string
	UserAgent     string
	Endpoint      string
	GroupName     string
	Transport     string
	SessionID     string
	JSONRPCID     string
	Headers       map[string]string
}

// WithRequestMeta attaches inbound request metadata to a context.
func WithRequestMeta(ctx context.Context, meta *RequestMeta) context.Context {
	if meta == nil {
		return ctx
	}
	return context.WithValue(ctx, requestMetaCtxKey, meta)
}

// RequestMetaFromContext returns the inbound RequestMeta attached to ctx, or an empty copy.
func RequestMetaFromContext(ctx context.Context) RequestMeta {
	if ctx == nil {
		return RequestMeta{}
	}
	if meta, ok := ctx.Value(requestMetaCtxKey).(*RequestMeta); ok && meta != nil {
		return *meta
	}
	return RequestMeta{}
}

// WithCallKind marks the invocation kind (e.g. "discovery") on the context.
func WithCallKind(ctx context.Context, kind string) context.Context {
	return context.WithValue(ctx, callKindCtxKey, kind)
}

// CallKindFromContext returns the call kind set on ctx, defaulting to "tool".
func CallKindFromContext(ctx context.Context) string {
	if ctx == nil {
		return "tool"
	}
	if kind, ok := ctx.Value(callKindCtxKey).(string); ok && kind != "" {
		return kind
	}
	return "tool"
}

var sensitiveHeaderNames = map[string]struct{}{
	"authorization":       {},
	"proxy-authorization": {},
	"cookie":              {},
	"set-cookie":          {},
	"x-api-key":           {},
	"x-auth-token":        {},
	"api-key":             {},
}

var sensitiveKeyPattern = regexp.MustCompile(`(?i)(password|passwd|secret|token|api[_-]?key|authorization|private[_-]?key|credential|cookie)`)

// SanitizeHeaders copies HTTP headers while redacting authentication and secret headers.
func SanitizeHeaders(h http.Header) map[string]string {
	if len(h) == 0 {
		return nil
	}
	out := make(map[string]string, len(h))
	for k, vals := range h {
		lower := strings.ToLower(k)
		if _, sensitive := sensitiveHeaderNames[lower]; sensitive || sensitiveKeyPattern.MatchString(lower) {
			out[k] = "[REDACTED]"
			continue
		}
		joined := strings.Join(vals, ", ")
		if len(joined) > 512 {
			joined = joined[:512] + "...(truncated)"
		}
		out[k] = joined
	}
	return out
}

// SanitizePayload sanitizes sensitive keys while preserving original media base64 payloads,
// then marshals to compact JSON capped at maxBytes.
func SanitizePayload(v any, maxBytes int) (string, int64, bool) {
	if v == nil {
		return "", 0, false
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxPayloadBytes
	}

	// Normalize through JSON so structs (like mcp.CallToolResult) become inspectable maps/slices.
	rawBytes, err := json.Marshal(v)
	if err != nil {
		fallback := `{"_marshal_error":` + quoteJSONString(err.Error()) + `}`
		return fallback, int64(len(fallback)), false
	}
	origSize := int64(len(rawBytes))

	var generic any
	hasGeneric := false
	if err := json.Unmarshal(rawBytes, &generic); err == nil {
		generic = sanitizeAny(generic)
		hasGeneric = true
		if b, err := json.Marshal(generic); err == nil {
			rawBytes = b
		}
	}

	if len(rawBytes) <= maxBytes {
		return string(rawBytes), origSize, false
	}

	// Prefer structured leaf-string truncation so the outer MCP JSON envelope stays valid
	// and downstream viewers (Model View, preview extractors) can still parse it cleanly.
	if hasGeneric {
		for _, limit := range []int{maxBytes / 2, maxBytes / 4, maxBytes / 8, 2048, 512, 128} {
			if limit < 64 {
				limit = 64
			}
			shrunk := truncateStringsAny(generic, limit)
			if b, err := json.Marshal(shrunk); err == nil && len(b) <= maxBytes {
				return string(b), origSize, true
			}
		}
	}

	// Last-resort UTF-8 boundary truncation if the envelope structure itself exceeds maxBytes.
	truncated := truncateUTF8(string(rawBytes), maxBytes)
	return truncated, origSize, true
}

func truncateStringsAny(v any, maxStrBytes int) any {
	const suffix = "\n... (truncated)"
	switch val := v.(type) {
	case string:
		if len(val) <= maxStrBytes {
			return val
		}
		keep := maxStrBytes - len(suffix)
		if keep < 16 {
			keep = 16
		}
		return truncateUTF8(val, keep) + suffix
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, elem := range val {
			out[k] = truncateStringsAny(elem, maxStrBytes)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, elem := range val {
			out[i] = truncateStringsAny(elem, maxStrBytes)
		}
		return out
	default:
		return v
	}
}

func sanitizeAny(v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, elem := range val {
			if sensitiveKeyPattern.MatchString(k) {
				out[k] = "[REDACTED]"
			} else {
				out[k] = sanitizeAny(elem)
			}
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, elem := range val {
			out[i] = sanitizeAny(elem)
		}
		return out
	default:
		return v
	}
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	b := []byte(s[:maxBytes])
	// Trim any trailing incomplete UTF-8 rune bytes.
	for len(b) > 0 && (b[len(b)-1]&0xc0) == 0x80 {
		b = b[:len(b)-1]
	}
	if len(b) > 0 && (b[len(b)-1]&0x80) != 0 {
		b = b[:len(b)-1]
	}
	return string(b)
}

func quoteJSONString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
