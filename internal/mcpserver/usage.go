package mcpserver

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"web2pc/internal/telemetry"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const reqCtxKey ctxKey = "call_tool_req"

func withToolRequest(ctx context.Context, req *mcp.CallToolRequest) context.Context {
	if req == nil {
		return ctx
	}
	return context.WithValue(ctx, reqCtxKey, req)
}

func extractUsageFromContext(ctx context.Context, reqBytes int) telemetry.UsageMetrics {
	u := telemetry.UsageMetrics{ReqBytes: reqBytes}
	req, _ := ctx.Value(reqCtxKey).(*mcp.CallToolRequest)
	if req == nil {
		return u
	}
	if req.Params != nil {
		applyMetaMap(&u, req.Params.GetMeta())
	}
	if extra := req.GetExtra(); extra != nil && extra.Header != nil {
		applyUsageHeaders(&u, extra.Header)
	}
	return u
}

func applyMetaMap(u *telemetry.UsageMetrics, meta map[string]any) {
	if len(meta) == 0 {
		return
	}
	if nested, ok := meta["usage"].(map[string]any); ok {
		applyMetaFields(u, nested)
	}
	applyMetaFields(u, meta)
}

func applyMetaFields(u *telemetry.UsageMetrics, m map[string]any) {
	if s, ok := m["model"].(string); ok && strings.TrimSpace(s) != "" && u.Model == "" {
		u.Model = strings.TrimSpace(s)
	}
	assignFirstInt(m, &u.InputTokens, "input_tokens", "prompt_tokens")
	assignFirstInt(m, &u.OutputTokens, "output_tokens", "completion_tokens")
	assignFirstInt(m, &u.TotalTokens, "total_tokens")
	assignFirstFloat(m, &u.CostUSD, "cost_usd", "cost")
}

func applyUsageHeaders(u *telemetry.UsageMetrics, h http.Header) {
	if u.Model == "" {
		if m := strings.TrimSpace(h.Get("X-Model")); m != "" {
			u.Model = m
		}
	}
	assignHeaderInt(h, &u.InputTokens, "X-Usage-Input-Tokens")
	assignHeaderInt(h, &u.OutputTokens, "X-Usage-Output-Tokens")
	assignHeaderInt(h, &u.TotalTokens, "X-Usage-Total-Tokens")
	assignHeaderFloat(h, &u.CostUSD, "X-Usage-Cost-Usd")
}

func assignFirstInt(m map[string]any, dst **int64, keys ...string) {
	if *dst != nil {
		return
	}
	for _, k := range keys {
		if v, ok := anyToInt64(m[k]); ok {
			*dst = &v
			return
		}
	}
}

func assignFirstFloat(m map[string]any, dst **float64, keys ...string) {
	if *dst != nil {
		return
	}
	for _, k := range keys {
		if v, ok := anyToFloat64(m[k]); ok {
			*dst = &v
			return
		}
	}
}

func assignHeaderInt(h http.Header, dst **int64, key string) {
	if *dst != nil {
		return
	}
	raw := strings.TrimSpace(h.Get(key))
	if raw == "" {
		return
	}
	if v, err := strconv.ParseInt(raw, 10, 64); err == nil && v >= 0 {
		*dst = &v
	}
}

func assignHeaderFloat(h http.Header, dst **float64, key string) {
	if *dst != nil {
		return
	}
	raw := strings.TrimSpace(h.Get(key))
	if raw == "" {
		return
	}
	if v, err := strconv.ParseFloat(raw, 64); err == nil && v >= 0 {
		*dst = &v
	}
}

func anyToInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		if n >= 0 {
			return int64(n), true
		}
	case int64:
		if n >= 0 {
			return n, true
		}
	case int:
		if n >= 0 {
			return int64(n), true
		}
	}
	return 0, false
}

func anyToFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		if n >= 0 {
			return n, true
		}
	case int64:
		if n >= 0 {
			return float64(n), true
		}
	case int:
		if n >= 0 {
			return float64(n), true
		}
	}
	return 0, false
}
