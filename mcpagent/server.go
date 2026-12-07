package mcpagent

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const agentToolVersion = "1.0.0"

type Agent struct {
	cfg         Config
	semaphore   chan struct{}
	toolTimeout time.Duration
	rateMu      sync.Mutex
	rateWindow  time.Time
	rateCount   int
}

type auditMarker struct {
	toolCall atomic.Bool
	audited  atomic.Bool
}

type auditMarkerKey struct{}

type countingResponseWriter struct {
	http.ResponseWriter
	bytes int64
}

func (w *countingResponseWriter) Write(data []byte) (int, error) {
	written, err := w.ResponseWriter.Write(data)
	w.bytes += int64(written)
	return written, err
}

func (w *countingResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func newAgent(cfg Config) *Agent {
	timeout := cfg.DBTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &Agent{
		cfg:         cfg,
		semaphore:   make(chan struct{}, cfg.MaxConcurrency),
		toolTimeout: timeout,
	}
}

func (a *Agent) httpHandler(server *mcp.Server) http.Handler {
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return server
	}, &mcp.StreamableHTTPOptions{
		Stateless:                    true,
		JSONResponse:                 true,
		PropagateRequestCancellation: true,
		OnRequestSummary: func(ctx context.Context, summary mcp.StreamableHTTPRequestSummary) {
			if marker, ok := ctx.Value(auditMarkerKey{}).(*auditMarker); ok && summary.Method == "tools/call" {
				marker.toolCall.Store(true)
			}
		},
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if !a.authorized(r) {
			auditHTTPFailure(r.Context(), &a.cfg, StatusUnauthorized)
			w.Header().Set("WWW-Authenticate", `Bearer realm="mcp-agent"`)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write(marshalHTTPError(StatusUnauthorized, "未授权"))
			return
		}
		marker := &auditMarker{}
		requestContext := context.WithValue(r.Context(), auditMarkerKey{}, marker)
		r = r.WithContext(requestContext)
		counter := &countingResponseWriter{ResponseWriter: w}
		mcpHandler.ServeHTTP(counter, r)
		if marker.toolCall.Load() && !marker.audited.Load() {
			writeAudit(r.Context(), &a.cfg, auditEntry{
				RequestID: requestIDFromContext(r.Context()),
				Caller:    "bearer-token",
				Bytes:     int(counter.bytes),
				Status:    StatusQueryFailed,
			})
		}
	})
}

func (a *Agent) authorized(r *http.Request) bool {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return false
	}
	scheme, token, ok := strings.Cut(strings.TrimSpace(values[0]), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return false
	}
	token = strings.TrimSpace(token)
	if token == "" || strings.ContainsAny(token, " \t\r\n") {
		return false
	}
	actual := sha256.Sum256([]byte(token))
	expected := sha256.Sum256([]byte(a.cfg.Token))
	return subtle.ConstantTimeCompare(actual[:], expected[:]) == 1
}

func marshalHTTPError(status, message string) []byte {
	body, err := common.Marshal(map[string]any{
		"status": status,
		"error":  map[string]string{"code": "UNAUTHORIZED", "message": message},
	})
	if err != nil {
		return []byte(`{"status":"unauthorized","error":{"code":"UNAUTHORIZED","message":"未授权"}}`)
	}
	return body
}

func (a *Agent) execute(ctx context.Context, tool string, filters any, fn func(context.Context) Envelope) (result *mcp.CallToolResult, output Envelope, err error) {
	started := time.Now()
	defer func() {
		markToolAudited(ctx)
		if recovered := recover(); recovered != nil {
			output = a.failure(ctx, StatusQueryFailed, "INTERNAL_ERROR", "工具执行失败", nil)
			result = a.resultFor(output)
			err = nil
		}
		auditTool(ctx, &a.cfg, tool, filters, output, started)
	}()

	if ctx.Err() != nil {
		output = a.failure(ctx, StatusQueryFailed, "CONTEXT_CANCELED", "请求已取消", nil)
		return a.resultFor(output), output, nil
	}
	if retryAfter := a.allowRequest(); retryAfter > 0 {
		output = a.failure(ctx, StatusRateLimited, "RATE_LIMITED", "请求过于频繁", nil)
		output.Meta.RetryAfter = retryAfter
		return a.resultFor(output), output, nil
	}
	select {
	case a.semaphore <- struct{}{}:
		defer func() { <-a.semaphore }()
	default:
		output = a.failure(ctx, StatusRateLimited, "CONCURRENCY_LIMIT", "并发查询已达到上限", nil)
		output.Meta.RetryAfter = 1
		return a.resultFor(output), output, nil
	}

	callCtx, cancel := context.WithTimeout(ctx, a.toolTimeout)
	defer cancel()
	output = fn(callCtx)
	if output.Status == "" {
		output.Status = StatusOK
	}
	a.limitEnvelope(&output)
	if output.Meta.RequestID == "" {
		output.Meta.RequestID = requestIDFromContext(ctx)
	}
	if errors.Is(callCtx.Err(), context.DeadlineExceeded) && !statusIsError(output.Status) {
		timeRange := output.Meta.TimeRange
		output = a.failure(ctx, StatusQueryFailed, "DB_TIMEOUT", "查询超时", output.Meta.Sources)
		output.Meta.TimeRange = timeRange
	}
	result = a.resultFor(output)
	return result, output, nil
}

func markToolAudited(ctx context.Context) {
	if marker, ok := ctx.Value(auditMarkerKey{}).(*auditMarker); ok {
		marker.audited.Store(true)
	}
}

func (a *Agent) limitEnvelope(output *Envelope) {
	if wireEnvelopeSize(output) <= a.cfg.MaxResponseBytes {
		return
	}
	if statusIsError(output.Status) {
		output.Data = nil
		output.Meta.Warnings = nil
		if output.Error != nil {
			output.Error.Message = truncateUTF8Bytes(output.Error.Message, 256)
		}
		return
	}
	output.Status = StatusTruncated
	output.Meta.Truncated = true
	output.Meta.HasMore = false
	output.Data = nil
	output.Meta.Warnings = append(output.Meta.Warnings, "响应超过字节上限，已隐藏明细")
}

func (a *Agent) resultFor(output Envelope) *mcp.CallToolResult {
	result := &mcp.CallToolResult{IsError: statusIsError(output.Status)}
	if !result.IsError {
		return result
	}
	encoded, err := common.Marshal(output)
	if err != nil {
		result.Content = []mcp.Content{&mcp.TextContent{Text: "工具执行失败"}}
		return result
	}
	result.StructuredContent = json.RawMessage(encoded)
	result.Content = []mcp.Content{&mcp.TextContent{Text: string(encoded)}}
	return result
}

func (a *Agent) allowRequest() int {
	now := time.Now()
	a.rateMu.Lock()
	defer a.rateMu.Unlock()
	if a.rateWindow.IsZero() || now.Sub(a.rateWindow) >= time.Minute {
		a.rateWindow = now
		a.rateCount = 0
	}
	if a.rateCount >= a.cfg.RateLimitPerMinute {
		remaining := time.Until(a.rateWindow.Add(time.Minute))
		if remaining < 0 {
			remaining = 0
		}
		return int(remaining.Seconds()) + 1
	}
	a.rateCount++
	return 0
}

func (a *Agent) newMeta(ctx context.Context, sources ...string) Meta {
	if sources == nil {
		sources = []string{}
	}
	meta := Meta{
		RequestID:     requestIDFromContext(ctx),
		Sources:       sources,
		Redacted:      true,
		MissingFields: []string{},
		MissingLinks:  []string{},
		InstanceID:    a.cfg.InstanceID,
		MissingNodes:  []string{},
	}
	known := a.cfg.KnownInstanceIDs
	if len(known) == 0 {
		meta.Coverage = CoverageLocalInstance
		meta.Warnings = []string{"无法确认其他节点覆盖情况"}
		return meta
	}
	if len(known) == 1 && known[0] == a.cfg.InstanceID {
		meta.Coverage = CoverageSingleInstance
		return meta
	}
	meta.Coverage = CoverageLocalInstance
	for _, id := range known {
		if id != a.cfg.InstanceID {
			meta.MissingNodes = append(meta.MissingNodes, id)
		}
	}
	if len(meta.MissingNodes) == 0 {
		meta.Warnings = []string{"当前实例不在已知节点清单中"}
	}
	return meta
}

func (a *Agent) failure(ctx context.Context, status, code, message string, sources []string) Envelope {
	return errorEnvelope(status, code, message, a.newMeta(ctx, sources...))
}

func (a *Agent) queryFailure(ctx context.Context, err error, sources ...string) Envelope {
	if errors.Is(err, context.DeadlineExceeded) {
		return a.failure(ctx, StatusQueryFailed, "DB_TIMEOUT", "查询超时", sources)
	}
	if errors.Is(err, context.Canceled) {
		return a.failure(ctx, StatusQueryFailed, "CONTEXT_CANCELED", "查询已取消", sources)
	}
	return a.failure(ctx, StatusQueryFailed, "QUERY_FAILED", fmt.Sprintf("查询失败：%s", RedactText(err.Error())), sources)
}
