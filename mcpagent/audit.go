package mcpagent

import (
	"context"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
)

type auditEntry struct {
	RequestID  string     `json:"request_id"`
	Caller     string     `json:"caller"`
	Tool       string     `json:"tool"`
	Filters    any        `json:"filters,omitempty"`
	TimeRange  *TimeRange `json:"time_range,omitempty"`
	Count      int        `json:"count"`
	Bytes      int        `json:"bytes"`
	DurationMS int64      `json:"duration_ms"`
	Status     string     `json:"status"`
	InstanceID string     `json:"instance_id"`
	Redacted   bool       `json:"redacted"`
}

func writeAudit(ctx context.Context, cfg *Config, entry auditEntry) {
	entry.InstanceID = cfg.InstanceID
	entry.Redacted = true
	if entry.Filters != nil {
		entry.Filters = redactArbitrary(entry.Filters)
	}
	encoded, err := common.Marshal(entry)
	if err != nil {
		common.SysError(common.LogText("failed to encode MCP agent audit: %s", err.Error()))
		return
	}
	logger.LogInfo(ctx, "[MCP_AGENT_AUDIT] "+string(encoded))
}

func requestIDFromContext(ctx context.Context) string {
	if value, ok := ctx.Value(common.RequestIdKey).(string); ok && value != "" {
		return value
	}
	return common.NewRequestId()
}

func auditHTTPFailure(ctx context.Context, cfg *Config, status string) {
	writeAudit(ctx, cfg, auditEntry{
		RequestID: requestIDFromContext(ctx),
		Caller:    "anonymous",
		Status:    status,
	})
}

func auditTool(ctx context.Context, cfg *Config, tool string, filters any, envelope Envelope, started time.Time) {
	writeAudit(ctx, cfg, auditEntry{
		RequestID:  envelope.Meta.RequestID,
		Caller:     "bearer-token",
		Tool:       tool,
		Filters:    filters,
		TimeRange:  envelope.Meta.TimeRange,
		Count:      envelope.Meta.Count,
		Bytes:      wireEnvelopeSize(&envelope),
		DurationMS: time.Since(started).Milliseconds(),
		Status:     envelope.Status,
	})
}
