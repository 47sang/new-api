package mcpagent

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/mcpagent/store"
	"github.com/QuantumNous/new-api/model"
)

type requestLogListData struct {
	Items []store.RequestLog `json:"items"`
	Total int64              `json:"total"`
}

type errorSummaryData struct {
	Groups  []errorGroup `json:"groups"`
	Scanned int          `json:"scanned"`
}

type errorGroup struct {
	ErrorType    string `json:"error_type"`
	Count        int    `json:"count"`
	RequestCount int    `json:"request_count"`
	Model        string `json:"model,omitempty"`
	ChannelID    int    `json:"channel_id"`
	ChannelName  string `json:"channel_name,omitempty"`
	LastSeen     string `json:"last_seen"`
	Sample       string `json:"sample"`
}

type sessionTimelineData struct {
	Items []store.SessionTurn `json:"items"`
	Total int64               `json:"total"`
}

func (a *Agent) listRequestLogs(ctx context.Context, input ListRequestLogsInput) Envelope {
	meta := a.newMeta(ctx, "logs")
	timeRange, limit, offset, err := validateCommon(input.CommonParams, false, 100, time.Now())
	if err != nil {
		return a.invalidArgument(meta, err)
	}
	meta.TimeRange = &timeRange
	if err := validatePositiveID(input.ChannelID, "channel_id"); err != nil {
		return a.invalidArgument(meta, err)
	}
	if err := validatePositiveID(input.UserID, "user_id"); err != nil {
		return a.invalidArgument(meta, err)
	}
	if err := validateText(input.Model, 200, "model"); err != nil {
		return a.invalidArgument(meta, err)
	}
	if err := validateText(input.TokenName, 200, "token_name"); err != nil {
		return a.invalidArgument(meta, err)
	}
	if err := validateText(input.Group, 64, "group"); err != nil {
		return a.invalidArgument(meta, err)
	}
	if input.RequestID != "" {
		if err := validateRequestID(input.RequestID, "request_id"); err != nil {
			return a.invalidArgument(meta, err)
		}
	}
	if input.UpstreamRequestID != "" {
		if err := validateID(input.UpstreamRequestID, "upstream_request_id", 128); err != nil {
			return a.invalidArgument(meta, err)
		}
	}
	logType, err := parseLogType(input.LogType)
	if err != nil {
		return a.invalidArgument(meta, err)
	}
	start, end := unixRange(timeRange)
	items, total, hasMore, nextCursor, err := store.ListRequestLogsWithCursor(ctx, store.LogFilter{
		Start: start, End: end, Model: input.Model, ChannelID: input.ChannelID, UserID: input.UserID,
		TokenName: input.TokenName, Group: input.Group, LogType: logType, RequestID: input.RequestID,
		UpstreamRequestID: input.UpstreamRequestID, Q: input.Q,
	}, limit, offset, input.Cursor)
	if errors.Is(err, store.ErrInvalidCursor) {
		return a.invalidArgument(meta, errors.New("cursor 非法或当前数据库不支持"))
	}
	if errors.Is(err, store.ErrCursorCollision) {
		return errorEnvelope(StatusQueryFailed, "CURSOR_COLLISION", "ClickHouse 存在重复排序元组，无法稳定分页", meta)
	}
	if err != nil {
		return a.queryFailure(ctx, err, "logs")
	}
	items = sanitizeRequestLogs(items)
	envelope := Envelope{Status: StatusOK, Meta: meta}
	fitList(&a.cfg, &envelope, items, offset, hasMore, func(items []store.RequestLog) any {
		return requestLogListData{Items: items, Total: total}
	})
	if page, ok := envelope.Data.(requestLogListData); ok {
		for _, item := range page.Items {
			if item.RedactionTruncated {
				envelope.Status = StatusTruncated
				envelope.Meta.Truncated = true
				break
			}
		}
	}
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		envelope.Meta.Cursor = nextCursor
		if page, ok := envelope.Data.(requestLogListData); ok {
			if len(page.Items) > 0 && (hasMore || envelope.Meta.Truncated) {
				envelope.Meta.Cursor = store.RequestLogCursor(page.Items[len(page.Items)-1])
			} else if len(page.Items) == 0 && envelope.Meta.Truncated && len(items) > 0 {
				envelope.Meta.Cursor = store.RequestLogCursor(items[0])
			}
		}
	}
	return envelope
}

func (a *Agent) getRequestLog(ctx context.Context, input GetRequestLogInput) Envelope {
	meta := a.newMeta(ctx, "logs")
	if (input.LogID == nil && input.RequestID == "") || (input.LogID != nil && input.RequestID != "") {
		return a.invalidArgument(meta, errors.New("log_id 与 request_id 必须且只能提供一个"))
	}
	if input.LogID != nil && *input.LogID <= 0 {
		return a.invalidArgument(meta, errors.New("log_id 必须是正整数"))
	}
	if input.RequestID != "" {
		if err := validateRequestID(input.RequestID, "request_id"); err != nil {
			return a.invalidArgument(meta, err)
		}
	}
	item, matches, err := store.GetRequestLog(ctx, input.LogID, input.RequestID)
	if errors.Is(err, store.ErrLogIDUnsupported) {
		return errorEnvelope(StatusQueryFailed, "LOG_ID_UNSUPPORTED", "ClickHouse 日志库不支持按 log_id 查询", meta)
	}
	if errors.Is(err, store.ErrNotFound) {
		return Envelope{Status: StatusNotFound, Meta: meta}
	}
	if err != nil {
		return a.queryFailure(ctx, err, "logs")
	}
	if matches > 1 {
		meta.Warnings = append(meta.Warnings, "request_id 命中多条日志，已返回最新一条")
	}
	meta.Count = 1
	item = sanitizeRequestLog(item)
	meta.TimeRange = &TimeRange{Start: item.OccurredAt, End: item.OccurredAt}
	status := StatusOK
	if item.RedactionTruncated {
		status = StatusTruncated
		meta.Truncated = true
	}
	return Envelope{Status: status, Data: item, Meta: meta}
}

func (a *Agent) getErrorSummary(ctx context.Context, input GetErrorSummaryInput) Envelope {
	meta := a.newMeta(ctx, "logs")
	timeRange, limit, offset, err := validateCommon(input.CommonParams, false, 100, time.Now())
	if err != nil {
		return a.invalidArgument(meta, err)
	}
	meta.TimeRange = &timeRange
	if err := validatePositiveID(input.ChannelID, "channel_id"); err != nil {
		return a.invalidArgument(meta, err)
	}
	if err := validateText(input.Model, 200, "model"); err != nil {
		return a.invalidArgument(meta, err)
	}
	start, end := unixRange(timeRange)
	logs, scannedMore, err := store.ListErrorLogs(ctx, store.LogFilter{
		Start: start, End: end, Model: input.Model, ChannelID: input.ChannelID, Q: input.Q,
	}, 1000)
	if err != nil {
		return a.queryFailure(ctx, err, "logs")
	}
	logs = sanitizeRequestLogs(logs)
	allGroups := aggregateErrors(logs)
	groups := []errorGroup{}
	if offset < len(allGroups) {
		groups = allGroups[offset:]
	}
	hasMore := len(groups) > limit
	if hasMore {
		groups = groups[:limit]
	}
	truncated := scannedMore || hasMore
	meta.Truncated = truncated
	status := StatusOK
	if truncated {
		status = StatusTruncated
	}
	envelope := Envelope{Status: status, Meta: meta}
	fitList(&a.cfg, &envelope, groups, offset, hasMore, func(groups []errorGroup) any {
		return errorSummaryData{Groups: groups, Scanned: len(logs)}
	})
	return envelope
}

func (a *Agent) getSessionTimeline(ctx context.Context, input GetSessionTimelineInput) Envelope {
	meta := a.newMeta(ctx, "logs", "request_response")
	if err := validateID(input.SessionID, "session_id", 64); err != nil {
		return a.invalidArgument(meta, err)
	}
	limit, offset, err := validatePagination(input.Limit, input.Offset, 50, 100)
	if err != nil {
		return a.invalidArgument(meta, err)
	}
	items, total, hasMore, err := store.ListSessionTurns(ctx, input.SessionID, limit, offset)
	if errors.Is(err, store.ErrRecordingDisabled) {
		return Envelope{Status: StatusRecordingDisabled, Meta: meta}
	}
	if err != nil {
		return a.queryFailure(ctx, err, "logs", "request_response")
	}
	for i := range items {
		if items[i].Log != nil {
			sanitized := sanitizeRequestLog(*items[i].Log)
			items[i].Log = &sanitized
		}
	}
	if len(items) > 0 {
		meta.TimeRange = &TimeRange{Start: items[0].OccurredAt, End: items[len(items)-1].OccurredAt}
	}
	envelope := Envelope{Status: StatusOK, Meta: meta}
	fitList(&a.cfg, &envelope, items, offset, hasMore, func(items []store.SessionTurn) any {
		return sessionTimelineData{Items: items, Total: total}
	})
	return envelope
}

func (a *Agent) invalidArgument(meta Meta, err error) Envelope {
	meta.Count = 0
	return errorEnvelope(StatusQueryFailed, "INVALID_ARGUMENT", RedactText(err.Error()), meta)
}

func sanitizeRequestLog(item store.RequestLog) store.RequestLog {
	var tokenTruncated, channelTruncated, errorTruncated bool
	item.TokenName, tokenTruncated = redactTextWithStatus(item.TokenName)
	item.ChannelName, channelTruncated = redactTextWithStatus(item.ChannelName)
	item.ErrorSummary, errorTruncated = redactTextWithStatus(item.ErrorSummary)
	item.RedactionTruncated = tokenTruncated || channelTruncated || errorTruncated
	return item
}

func sanitizeRequestLogs(items []store.RequestLog) []store.RequestLog {
	for i := range items {
		items[i] = sanitizeRequestLog(items[i])
	}
	return items
}

func unixRange(timeRange TimeRange) (int64, int64) {
	start, _ := parseISOTime(timeRange.Start)
	end, _ := parseISOTime(timeRange.End)
	return start.Unix(), end.Unix()
}

func parseLogType(value string) (int, error) {
	normalized, err := normalizeEnum(value, "all", "all", "topup", "consume", "manage", "system", "error", "refund", "login")
	if err != nil {
		return 0, err
	}
	switch normalized {
	case "topup":
		return model.LogTypeTopup, nil
	case "consume":
		return model.LogTypeConsume, nil
	case "manage":
		return model.LogTypeManage, nil
	case "system":
		return model.LogTypeSystem, nil
	case "error":
		return model.LogTypeError, nil
	case "refund":
		return model.LogTypeRefund, nil
	case "login":
		return model.LogTypeLogin, nil
	default:
		return 0, nil
	}
}

func aggregateErrors(logs []store.RequestLog) []errorGroup {
	type groupKey struct {
		errorType string
		model     string
		channelID int
	}
	groups := make(map[groupKey]*errorGroup)
	requests := make(map[groupKey]map[string]struct{})
	for _, log := range logs {
		key := groupKey{errorType: classifyError(log.ErrorSummary), model: log.Model, channelID: log.ChannelID}
		group := groups[key]
		if group == nil {
			group = &errorGroup{ErrorType: key.errorType, Model: key.model, ChannelID: key.channelID, ChannelName: log.ChannelName, LastSeen: log.OccurredAt, Sample: truncateRunes(log.ErrorSummary, 512)}
			groups[key] = group
			requests[key] = make(map[string]struct{})
		}
		group.Count++
		if log.OccurredAt > group.LastSeen {
			group.LastSeen = log.OccurredAt
		}
		requestKey := log.RequestID
		if requestKey == "" {
			if log.LogID != nil {
				requestKey = "log:" + strconv.Itoa(*log.LogID)
			} else {
				requestKey = "unknown:" + log.OccurredAt
			}
		}
		requests[key][requestKey] = struct{}{}
	}
	result := make([]errorGroup, 0, len(groups))
	for key, group := range groups {
		group.RequestCount = len(requests[key])
		result = append(result, *group)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Count != result[j].Count {
			return result[i].Count > result[j].Count
		}
		if result[i].LastSeen != result[j].LastSeen {
			return result[i].LastSeen > result[j].LastSeen
		}
		if result[i].ErrorType != result[j].ErrorType {
			return result[i].ErrorType < result[j].ErrorType
		}
		if result[i].Model != result[j].Model {
			return result[i].Model < result[j].Model
		}
		return result[i].ChannelID < result[j].ChannelID
	})
	return result
}

func classifyError(value string) string {
	lower := strings.ToLower(value)
	switch {
	case strings.Contains(lower, "rate limit") || strings.Contains(lower, "429") || strings.Contains(lower, "too many requests"):
		return "rate_limit"
	case strings.Contains(lower, "timeout") || strings.Contains(lower, "deadline exceeded"):
		return "timeout"
	case strings.Contains(lower, "content filter") || strings.Contains(lower, "sensitive") || strings.Contains(lower, "moderation"):
		return "content_filter"
	case strings.Contains(lower, "unauthorized") || strings.Contains(lower, "invalid api key") || strings.Contains(lower, "401"):
		return "authentication"
	case strings.Contains(lower, "502") || strings.Contains(lower, "503") || strings.Contains(lower, "bad gateway") || strings.Contains(lower, "5xx"):
		return "upstream_5xx"
	default:
		return "unknown"
	}
}
