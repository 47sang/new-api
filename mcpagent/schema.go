package mcpagent

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
)

const (
	StatusOK                = "ok"
	StatusPending           = "pending"
	StatusNotFound          = "not_found"
	StatusRecordingDisabled = "recording_disabled"
	StatusLogsUnavailable   = "logs_unavailable"
	StatusTruncated         = "truncated"
	StatusQueryFailed       = "query_failed"
	StatusUnauthorized      = "unauthorized"
	StatusForbidden         = "forbidden"
	StatusRateLimited       = "rate_limited"

	CoverageSingleInstance = "single_instance"
	CoverageLocalInstance  = "local_instance"
)

// CommonParams 是数据库类工具的共同筛选参数。
type CommonParams struct {
	Window    string `json:"window,omitempty" jsonschema:"时间窗口：数据库 1h/24h/7d，系统日志 1h/24h；数据库默认 24h，系统日志默认 1h"`
	StartTime string `json:"start_time,omitempty" jsonschema:"ISO 8601 开始时间，显式传入时覆盖 window"`
	EndTime   string `json:"end_time,omitempty" jsonschema:"ISO 8601 结束时间，不得早于开始时间"`
	Limit     *int   `json:"limit,omitempty" jsonschema:"返回数量，默认 20；数据库 1 到 100，系统日志 1 到 2000"`
	Offset    *int   `json:"offset,omitempty" jsonschema:"分页偏移，默认 0，不得小于 0"`
	Q         string `json:"q,omitempty" jsonschema:"关键词，最长 200 字"`
}

type ListRequestLogsInput struct {
	CommonParams
	Model             string `json:"model,omitempty" jsonschema:"模型名，精确匹配"`
	ChannelID         *int   `json:"channel_id,omitempty" jsonschema:"渠道号，正整数"`
	UserID            *int   `json:"user_id,omitempty" jsonschema:"用户号，正整数"`
	TokenName         string `json:"token_name,omitempty" jsonschema:"令牌名，精确匹配"`
	Group             string `json:"group,omitempty" jsonschema:"分组，精确匹配"`
	LogType           string `json:"log_type,omitempty" jsonschema:"all、topup、consume、manage、system、error、refund 或 login"`
	RequestID         string `json:"request_id,omitempty" jsonschema:"网关请求号，精确匹配"`
	UpstreamRequestID string `json:"upstream_request_id,omitempty" jsonschema:"上游请求号，精确匹配"`
	Cursor            string `json:"cursor,omitempty" jsonschema:"ClickHouse 稳定键集游标；传入后忽略 offset"`
}

type GetRequestLogInput struct {
	LogID     *int   `json:"log_id,omitempty" jsonschema:"日志号，与 request_id 二选一"`
	RequestID string `json:"request_id,omitempty" jsonschema:"网关请求号，与 log_id 二选一"`
}

type GetRequestDiagnosisInput struct {
	TraceID                string `json:"trace_id,omitempty" jsonschema:"业务追踪号，按网关请求号解析"`
	RequestID              string `json:"request_id,omitempty" jsonschema:"网关请求号"`
	UpstreamRequestID      string `json:"upstream_request_id,omitempty" jsonschema:"上游请求号"`
	TaskID                 string `json:"task_id,omitempty" jsonschema:"网关任务号"`
	LogID                  *int   `json:"log_id,omitempty" jsonschema:"日志号"`
	IncludeSystemLogs      bool   `json:"include_system_logs,omitempty" jsonschema:"是否附带相关系统日志片段"`
	IncludeRequestResponse bool   `json:"include_request_response,omitempty" jsonschema:"是否附带请求响应元数据"`
}

type GetErrorSummaryInput struct {
	CommonParams
	Model     string `json:"model,omitempty" jsonschema:"模型名，精确匹配"`
	ChannelID *int   `json:"channel_id,omitempty" jsonschema:"渠道号，正整数"`
}

type GetSessionTimelineInput struct {
	SessionID string `json:"session_id" jsonschema:"会话标识"`
	Limit     *int   `json:"limit,omitempty" jsonschema:"返回轮数，默认 50，范围 1 到 100"`
	Offset    *int   `json:"offset,omitempty" jsonschema:"分页偏移，默认 0"`
}

type GetRequestResponseInput struct {
	RequestID   string `json:"request_id" jsonschema:"网关请求号"`
	IncludeBody bool   `json:"include_body,omitempty" jsonschema:"是否显式请求脱敏后的请求与响应正文"`
}

type ListTasksInput struct {
	CommonParams
	TaskID    string `json:"task_id,omitempty" jsonschema:"网关任务号，精确匹配"`
	Platform  string `json:"platform,omitempty" jsonschema:"平台，最长 64 字"`
	Status    string `json:"status,omitempty" jsonschema:"not_start、submitted、queued、in_progress、failure、success 或 unknown"`
	Action    string `json:"action,omitempty" jsonschema:"任务动作，最长 64 字"`
	ChannelID *int   `json:"channel_id,omitempty" jsonschema:"渠道号，正整数"`
}

type GetTaskInput struct {
	TaskID string `json:"task_id" jsonschema:"网关任务号"`
}

type GetTaskArtifactsInput struct {
	TaskID string `json:"task_id" jsonschema:"网关任务号"`
}

type ListChannelsInput struct {
	Q      string `json:"q,omitempty" jsonschema:"名称关键词，最长 200 字"`
	Type   *int   `json:"type,omitempty" jsonschema:"渠道类型，正整数"`
	Status string `json:"status,omitempty" jsonschema:"all、enabled 或 disabled，默认 all"`
	Group  string `json:"group,omitempty" jsonschema:"分组，精确匹配"`
	Model  string `json:"model,omitempty" jsonschema:"模型关键词"`
	Limit  *int   `json:"limit,omitempty" jsonschema:"返回数量，默认 20，范围 1 到 100"`
	Offset *int   `json:"offset,omitempty" jsonschema:"分页偏移，默认 0"`
}

type GetChannelInput struct {
	ChannelID int `json:"channel_id" jsonschema:"渠道号，正整数"`
}

type GetGatewayHealthInput struct{}

type SearchSystemLogsInput struct {
	CommonParams
	Level             string `json:"level,omitempty" jsonschema:"all、debug、info、warn、error 或 fatal"`
	RequestID         string `json:"request_id,omitempty" jsonschema:"网关请求号或 trace_id，支持命名空间前缀匹配"`
	UpstreamRequestID string `json:"upstream_request_id,omitempty" jsonschema:"上游请求号"`
	TaskID            string `json:"task_id,omitempty" jsonschema:"任务号"`
	Module            string `json:"module,omitempty" jsonschema:"模块关键词，最长 64 字"`
	Before            *int   `json:"before,omitempty" jsonschema:"匹配行前文，0 到 20 行"`
	After             *int   `json:"after,omitempty" jsonschema:"匹配行后文，0 到 20 行"`
	Cursor            string `json:"cursor,omitempty" jsonschema:"跨文件系统日志游标，传入后忽略 offset"`
}

type TimeRange struct {
	Start string `json:"start"`
	End   string `json:"end"`
}

type Meta struct {
	RequestID     string     `json:"request_id"`
	TimeRange     *TimeRange `json:"time_range,omitempty"`
	Count         int        `json:"count"`
	HasMore       bool       `json:"has_more"`
	Truncated     bool       `json:"truncated"`
	Sources       []string   `json:"sources"`
	Redacted      bool       `json:"redacted"`
	MissingFields []string   `json:"missing_fields"`
	MissingLinks  []string   `json:"missing_links"`
	InstanceID    string     `json:"instance_id"`
	Coverage      string     `json:"coverage"`
	MissingNodes  []string   `json:"missing_nodes"`
	Warnings      []string   `json:"warnings,omitempty"`
	NextOffset    *int       `json:"next_offset,omitempty"`
	Cursor        string     `json:"cursor,omitempty"`
	RetryAfter    int        `json:"retry_after_seconds,omitempty"`
}

type ToolError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type Envelope struct {
	Status string     `json:"status"`
	Data   any        `json:"data,omitempty"`
	Error  *ToolError `json:"error,omitempty"`
	Meta   Meta       `json:"meta"`
}

func statusIsError(status string) bool {
	return status == StatusQueryFailed || status == StatusForbidden || status == StatusRateLimited
}

func errorEnvelope(status, code, message string, meta Meta) Envelope {
	return Envelope{Status: status, Error: &ToolError{Code: code, Message: message}, Meta: meta}
}

func validateCommon(params CommonParams, system bool, maxLimit int, now time.Time) (TimeRange, int, int, error) {
	defaultWindow := 24 * time.Hour
	allowedWindows := map[string]time.Duration{"1h": time.Hour, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour}
	if system {
		defaultWindow = time.Hour
		allowedWindows = map[string]time.Duration{"1h": time.Hour, "24h": 24 * time.Hour}
	}
	if err := validateText(params.Q, 200, "q"); err != nil {
		return TimeRange{}, 0, 0, err
	}
	limit, offset, err := validatePagination(params.Limit, params.Offset, 20, maxLimit)
	if err != nil {
		return TimeRange{}, 0, 0, err
	}

	var start, end time.Time
	if params.StartTime == "" && params.EndTime == "" {
		window := strings.ToLower(strings.TrimSpace(params.Window))
		if window == "" {
			window = "24h"
			if system {
				window = "1h"
			}
		}
		duration, ok := allowedWindows[window]
		if !ok {
			return TimeRange{}, 0, 0, fmt.Errorf("window 取值非法")
		}
		end = now
		start = end.Add(-duration)
	} else {
		end = now
		if params.EndTime != "" {
			end, err = parseISOTime(params.EndTime)
			if err != nil {
				return TimeRange{}, 0, 0, fmt.Errorf("end_time 必须是带时区的 ISO 8601 时间")
			}
		}
		start = end.Add(-defaultWindow)
		if params.StartTime == "" && strings.TrimSpace(params.Window) != "" {
			windowName := strings.ToLower(strings.TrimSpace(params.Window))
			duration, ok := allowedWindows[windowName]
			if !ok {
				return TimeRange{}, 0, 0, fmt.Errorf("window 取值非法")
			}
			start = end.Add(-duration)
		}
		if params.StartTime != "" {
			start, err = parseISOTime(params.StartTime)
			if err != nil {
				return TimeRange{}, 0, 0, fmt.Errorf("start_time 必须是带时区的 ISO 8601 时间")
			}
		}
	}
	maxWindow := 7 * 24 * time.Hour
	if system {
		maxWindow = 24 * time.Hour
	}
	if end.Before(start) {
		return TimeRange{}, 0, 0, fmt.Errorf("end_time 不得早于 start_time")
	}
	if end.Sub(start) > maxWindow {
		return TimeRange{}, 0, 0, fmt.Errorf("时间范围超过允许上限")
	}
	return TimeRange{Start: formatTime(start), End: formatTime(end)}, limit, offset, nil
}

func validatePagination(limitValue, offsetValue *int, defaultLimit, maxLimit int) (int, int, error) {
	limit := defaultLimit
	if limitValue != nil {
		limit = *limitValue
	}
	if limit < 1 || limit > maxLimit {
		return 0, 0, fmt.Errorf("limit 必须在 1 到 %d 之间", maxLimit)
	}
	offset := 0
	if offsetValue != nil {
		offset = *offsetValue
	}
	if offset < 0 {
		return 0, 0, fmt.Errorf("offset 不得小于 0")
	}
	return limit, offset, nil
}

func validateText(value string, maxRunes int, field string) error {
	if utf8.RuneCountInString(value) > maxRunes {
		return fmt.Errorf("%s 长度超过上限", field)
	}
	return nil
}

func validateID(value, field string, maxLength int) error {
	if value == "" {
		return fmt.Errorf("%s 不得为空", field)
	}
	if len(value) > maxLength || strings.ContainsAny(value, "\r\n\x00") {
		return fmt.Errorf("%s 格式非法", field)
	}
	return nil
}

func validateRequestID(value, field string) error {
	if err := validateID(value, field, 128); err != nil {
		return err
	}
	if len(value) < 8 || !validRequestID(value) {
		return fmt.Errorf("%s 格式非法", field)
	}
	return nil
}

func validRequestID(value string) bool {
	if len(value) < 8 || len(value) > 128 {
		return false
	}
	for i := range len(value) {
		c := value[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			continue
		}
		switch c {
		case '.', '_', ':', '-':
		default:
			return false
		}
	}
	return true
}

func validatePositiveID(value *int, field string) error {
	if value != nil && *value <= 0 {
		return fmt.Errorf("%s 必须是正整数", field)
	}
	return nil
}

func normalizeEnum(value, fallback string, allowed ...string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(value))
	if normalized == "" {
		normalized = fallback
	}
	for _, candidate := range allowed {
		if normalized == candidate {
			return normalized, nil
		}
	}
	return "", fmt.Errorf("枚举值 %q 非法", value)
}

func parseISOTime(value string) (time.Time, error) {
	return time.Parse(time.RFC3339Nano, strings.TrimSpace(value))
}

func formatTime(value time.Time) string {
	return value.In(time.Local).Format(time.RFC3339Nano)
}

func fitList[T any](cfg *Config, envelope *Envelope, items []T, offset int, hasMore bool, wrap func([]T) any) {
	envelope.Data = wrap(items)
	envelope.Meta.Count = len(items)
	envelope.Meta.HasMore = hasMore
	if hasMore {
		next := offset + len(items)
		envelope.Meta.NextOffset = &next
	}
	for {
		if wireEnvelopeSize(envelope) <= cfg.MaxResponseBytes {
			return
		}
		if len(items) == 0 {
			envelope.Status = StatusTruncated
			envelope.Meta.Truncated = true
			envelope.Meta.HasMore = true
			next := offset + 1
			envelope.Meta.NextOffset = &next
			return
		}
		items = items[:len(items)/2]
		envelope.Data = wrap(items)
		envelope.Meta.Count = len(items)
		envelope.Meta.Truncated = true
		envelope.Meta.HasMore = true
		envelope.Status = StatusTruncated
		next := offset + len(items)
		if len(items) == 0 {
			next = offset + 1
		}
		envelope.Meta.NextOffset = &next
	}
}

func envelopeSize(envelope *Envelope) int {
	data, err := common.Marshal(envelope)
	if err != nil {
		return cfgMaxInt
	}
	return len(data)
}

// wireEnvelopeSize 按 SDK 实际写入 structuredContent 与文本 content 的 JSON-RPC
// 外形计算，包含文本 content 的二次转义，避免按 envelope 两倍估算时低估。
func wireEnvelopeSize(envelope *Envelope) int {
	raw, err := common.Marshal(envelope)
	if err != nil {
		return cfgMaxInt
	}
	result := map[string]any{
		"content":           []map[string]string{{"type": "text", "text": string(raw)}},
		"structuredContent": json.RawMessage(raw),
	}
	if statusIsError(envelope.Status) {
		result["isError"] = true
	}
	wire, err := common.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "result": result})
	if err != nil {
		return cfgMaxInt
	}
	return len(wire) + 64
}

func envelopeBudget(cfg *Config) int {
	return max(128, cfg.MaxResponseBytes/3)
}

const cfgMaxInt = int(^uint(0) >> 1)
