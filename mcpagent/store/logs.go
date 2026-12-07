package store

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	ErrNotFound         = errors.New("record not found")
	ErrLogIDUnsupported = errors.New("log_id is not supported by the ClickHouse log database")
	ErrInvalidCursor    = errors.New("invalid log cursor")
	ErrCursorCollision  = errors.New("ClickHouse log cursor requires a unique created_at/request_id tuple")
)

type RequestLog struct {
	LogID             *int   `json:"log_id,omitempty"`
	RequestID         string `json:"request_id"`
	UpstreamRequestID string `json:"upstream_request_id,omitempty"`
	OccurredAt        string `json:"occurred_at"`
	Model             string `json:"model"`
	ChannelID         int    `json:"channel_id"`
	ChannelName       string `json:"channel_name,omitempty"`
	UserID            int    `json:"user_id"`
	TokenName         string `json:"token_name,omitempty"`
	LogType           string `json:"log_type"`
	UseTimeSeconds    int    `json:"use_time_seconds"`
	PromptTokens      int    `json:"prompt_tokens"`
	CompletionTokens  int    `json:"completion_tokens"`
	Quota             int    `json:"quota"`
	ErrorSummary      string `json:"error_summary,omitempty"`

	TaskID             string `json:"-"`
	SessionID          string `json:"-"`
	CreatedAt          int64  `json:"-"`
	RedactionTruncated bool   `json:"-"`
}

type LogFilter struct {
	Start             int64
	End               int64
	Model             string
	ChannelID         *int
	UserID            *int
	TokenName         string
	Group             string
	LogType           int
	RequestID         string
	TraceID           string
	UpstreamRequestID string
	Q                 string
	BeforeCreatedAt   int64
	BeforeRequestID   string
}

type logCursor struct {
	CreatedAt int64  `json:"created_at"`
	RequestID string `json:"request_id"`
}

func ListRequestLogs(ctx context.Context, filter LogFilter, limit, offset int) ([]RequestLog, int64, bool, error) {
	logs, total, hasMore, _, err := ListRequestLogsWithCursor(ctx, filter, limit, offset, "")
	return logs, total, hasMore, err
}

func ListRequestLogsWithCursor(ctx context.Context, filter LogFilter, limit, offset int, cursor string) ([]RequestLog, int64, bool, string, error) {
	if model.LOG_DB == nil {
		return nil, 0, false, "", errors.New("log database is not initialized")
	}
	if cursor != "" && !common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		return nil, 0, false, "", ErrInvalidCursor
	}
	if cursor != "" {
		decoded, err := decodeLogCursor(cursor)
		if err != nil {
			return nil, 0, false, "", err
		}
		filter.BeforeCreatedAt = decoded.CreatedAt
		filter.BeforeRequestID = decoded.RequestID
		offset = 0
	}
	countFilter := filter
	countFilter.BeforeCreatedAt = 0
	countFilter.BeforeRequestID = ""
	query := logQuery(model.LOG_DB.WithContext(ctx), countFilter)
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, false, "", err
	}
	var rows []model.Log
	if err := logQuery(model.LOG_DB.WithContext(ctx), filter).
		Select("id", "user_id", "created_at", "type", "content", "token_name", "model_name", "quota", "prompt_tokens", "completion_tokens", "use_time", "channel_id", "group", "request_id", "upstream_request_id", "other").
		Order(logOrder()).Limit(limit + 1).Offset(offset).Find(&rows).Error; err != nil {
		return nil, 0, false, "", err
	}
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		for i := 1; i < len(rows); i++ {
			if rows[i-1].CreatedAt == rows[i].CreatedAt && rows[i-1].RequestId == rows[i].RequestId {
				return nil, 0, false, "", ErrCursorCollision
			}
		}
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	logs := make([]RequestLog, 0, len(rows))
	for i := range rows {
		logs = append(logs, projectLog(&rows[i]))
	}
	if err := fillChannelNames(ctx, logs); err != nil {
		return nil, 0, false, "", err
	}
	nextCursor := ""
	if hasMore && common.UsingLogDatabase(common.DatabaseTypeClickHouse) && len(rows) > 0 {
		nextCursor = encodeLogCursor(logCursor{CreatedAt: rows[len(rows)-1].CreatedAt, RequestID: rows[len(rows)-1].RequestId})
	}
	return logs, total, hasMore, nextCursor, nil
}

func GetRequestLog(ctx context.Context, logID *int, requestID string) (RequestLog, int, error) {
	if logID != nil {
		if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
			return RequestLog{}, 0, ErrLogIDUnsupported
		}
		if model.LOG_DB == nil {
			return RequestLog{}, 0, errors.New("log database is not initialized")
		}
		var row model.Log
		if err := model.LOG_DB.WithContext(ctx).
			Select("id", "user_id", "created_at", "type", "content", "token_name", "model_name", "quota", "prompt_tokens", "completion_tokens", "use_time", "channel_id", "group", "request_id", "upstream_request_id", "other").
			Where("id = ?", *logID).First(&row).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return RequestLog{}, 0, ErrNotFound
			}
			return RequestLog{}, 0, err
		}
		projected := projectLog(&row)
		logs := []RequestLog{projected}
		if err := fillChannelNames(ctx, logs); err != nil {
			return RequestLog{}, 0, err
		}
		return logs[0], 1, nil
	}
	logs, total, _, err := ListRequestLogs(ctx, LogFilter{RequestID: requestID}, 2, 0)
	if err != nil {
		return RequestLog{}, 0, err
	}
	if len(logs) == 0 {
		return RequestLog{}, 0, ErrNotFound
	}
	return logs[0], int(total), nil
}

func GetLatestLogByTraceID(ctx context.Context, traceID string) (RequestLog, error) {
	logs, _, _, err := ListRequestLogs(ctx, LogFilter{TraceID: traceID}, 1, 0)
	if err != nil {
		return RequestLog{}, err
	}
	if len(logs) == 0 {
		return RequestLog{}, ErrNotFound
	}
	return logs[0], nil
}

func GetLatestLogByUpstreamRequestID(ctx context.Context, upstreamRequestID string) (RequestLog, error) {
	logs, _, _, err := ListRequestLogs(ctx, LogFilter{UpstreamRequestID: upstreamRequestID}, 1, 0)
	if err != nil {
		return RequestLog{}, err
	}
	if len(logs) == 0 {
		return RequestLog{}, ErrNotFound
	}
	return logs[0], nil
}

func ListErrorLogs(ctx context.Context, filter LogFilter, scanLimit int) ([]RequestLog, bool, error) {
	filter.LogType = model.LogTypeError
	logs, _, hasMore, err := ListRequestLogs(ctx, filter, scanLimit, 0)
	return logs, hasMore, err
}

func logQuery(db *gorm.DB, filter LogFilter) *gorm.DB {
	query := db.Model(&model.Log{})
	if filter.Start > 0 || filter.End > 0 {
		query = query.Where("created_at >= ? AND created_at <= ?", filter.Start, filter.End)
	}
	if filter.Model != "" {
		query = query.Where("model_name = ?", filter.Model)
	}
	if filter.ChannelID != nil {
		query = query.Where("channel_id = ?", *filter.ChannelID)
	}
	if filter.UserID != nil {
		query = query.Where("user_id = ?", *filter.UserID)
	}
	if filter.TokenName != "" {
		query = query.Where("token_name = ?", filter.TokenName)
	}
	if filter.Group != "" {
		query = query.Where(clause.Eq{Column: clause.Column{Name: "group"}, Value: filter.Group})
	}
	if filter.LogType != 0 {
		query = query.Where("type = ?", filter.LogType)
	}
	if filter.RequestID != "" {
		query = query.Where("request_id = ?", filter.RequestID)
	}
	if filter.TraceID != "" {
		if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
			query = query.Where("(request_id = ? OR request_id LIKE ?)", filter.TraceID, clickHouseLikePattern(filter.TraceID)+"-%")
		} else {
			query = query.Where("(request_id = ? OR request_id LIKE ? ESCAPE '!')", filter.TraceID, escapeLike(filter.TraceID)+"-%")
		}
	}
	if filter.UpstreamRequestID != "" {
		query = query.Where("upstream_request_id = ?", filter.UpstreamRequestID)
	}
	if filter.Q != "" {
		if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
			pattern := "%" + clickHouseLikePattern(filter.Q) + "%"
			query = query.Where("(model_name LIKE ? OR content LIKE ? OR token_name LIKE ? OR request_id LIKE ? OR upstream_request_id LIKE ?)", pattern, pattern, pattern, pattern, pattern)
		} else {
			pattern := "%" + escapeLike(filter.Q) + "%"
			query = query.Where("(model_name LIKE ? ESCAPE '!' OR content LIKE ? ESCAPE '!' OR token_name LIKE ? ESCAPE '!' OR request_id LIKE ? ESCAPE '!' OR upstream_request_id LIKE ? ESCAPE '!')", pattern, pattern, pattern, pattern, pattern)
		}
	}
	if filter.BeforeCreatedAt > 0 || filter.BeforeRequestID != "" {
		query = query.Where("(created_at < ? OR (created_at = ? AND request_id < ?))", filter.BeforeCreatedAt, filter.BeforeCreatedAt, filter.BeforeRequestID)
	}
	return query
}

func logOrder() string {
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		return "created_at desc, request_id desc"
	}
	return "created_at desc, id desc"
}

func escapeLike(value string) string {
	return strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(value)
}

func RequestLogCursor(item RequestLog) string {
	if item.CreatedAt <= 0 || item.RequestID == "" {
		return ""
	}
	return encodeLogCursor(logCursor{CreatedAt: item.CreatedAt, RequestID: item.RequestID})
}

func encodeLogCursor(cursor logCursor) string {
	encoded, _ := common.Marshal(cursor)
	return base64.RawURLEncoding.EncodeToString(encoded)
}

func decodeLogCursor(value string) (logCursor, error) {
	if len(value) > 512 {
		return logCursor{}, ErrInvalidCursor
	}
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return logCursor{}, ErrInvalidCursor
	}
	var cursor logCursor
	if err := common.Unmarshal(raw, &cursor); err != nil || cursor.CreatedAt <= 0 || cursor.RequestID == "" || len(cursor.RequestID) > 128 {
		return logCursor{}, ErrInvalidCursor
	}
	return cursor, nil
}

func clickHouseLikePattern(value string) string {
	return strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(value)
}

func projectLog(row *model.Log) RequestLog {
	projected := RequestLog{
		RequestID:         row.RequestId,
		UpstreamRequestID: row.UpstreamRequestId,
		OccurredAt:        formatUnix(row.CreatedAt),
		Model:             row.ModelName,
		ChannelID:         row.ChannelId,
		UserID:            row.UserId,
		TokenName:         row.TokenName,
		LogType:           logTypeName(row.Type),
		UseTimeSeconds:    row.UseTime,
		PromptTokens:      row.PromptTokens,
		CompletionTokens:  row.CompletionTokens,
		Quota:             row.Quota,
		ErrorSummary:      row.Content,
		CreatedAt:         row.CreatedAt,
	}
	if !common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		logID := row.Id
		projected.LogID = &logID
	}
	if row.Other != "" {
		var other map[string]json.RawMessage
		if err := common.UnmarshalJsonStr(row.Other, &other); err == nil {
			_ = common.Unmarshal(other["task_id"], &projected.TaskID)
			_ = common.Unmarshal(other["session_id"], &projected.SessionID)
		}
	}
	return projected
}

func fillChannelNames(ctx context.Context, logs []RequestLog) error {
	if len(logs) == 0 || model.DB == nil {
		return nil
	}
	ids := make([]int, 0)
	seen := make(map[int]struct{})
	for _, log := range logs {
		if log.ChannelID <= 0 {
			continue
		}
		if _, exists := seen[log.ChannelID]; exists {
			continue
		}
		seen[log.ChannelID] = struct{}{}
		ids = append(ids, log.ChannelID)
	}
	if len(ids) == 0 {
		return nil
	}
	var channels []model.Channel
	if err := model.DB.WithContext(ctx).Select("id", "name").Where("id IN ?", ids).Find(&channels).Error; err != nil {
		return err
	}
	names := make(map[int]string, len(channels))
	for i := range channels {
		names[channels[i].Id] = channels[i].Name
	}
	for i := range logs {
		logs[i].ChannelName = names[logs[i].ChannelID]
	}
	return nil
}

func formatUnix(value int64) string {
	return time.Unix(value, 0).In(time.Local).Format(time.RFC3339Nano)
}

func logTypeName(value int) string {
	switch value {
	case model.LogTypeTopup:
		return "topup"
	case model.LogTypeConsume:
		return "consume"
	case model.LogTypeManage:
		return "manage"
	case model.LogTypeSystem:
		return "system"
	case model.LogTypeError:
		return "error"
	case model.LogTypeRefund:
		return "refund"
	case model.LogTypeLogin:
		return "login"
	default:
		return "unknown"
	}
}
