package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/klauspost/compress/zstd"
	"gorm.io/gorm"
)

const (
	maxStoredBodyBytes  = 1 << 20
	maxRestoreBodyBytes = 1 << 20
	chunkMarkerPrefix   = "cdc1:"
)

var ErrRecordingDisabled = errors.New("request response recording is disabled")

type RequestResponse struct {
	RequestID    string `json:"request_id"`
	SessionID    string `json:"session_id,omitempty"`
	StatusCode   int    `json:"status_code"`
	IsStream     bool   `json:"is_stream"`
	IsCompleted  bool   `json:"is_completed"`
	ResponseSize int    `json:"response_size"`
	RecordedAt   string `json:"recorded_at"`
	BodyIncluded bool   `json:"body_included"`
	RequestBody  string `json:"request_body,omitempty"`
	ResponseBody string `json:"response_body,omitempty"`
	Truncated    bool   `json:"truncated"`
}

type SessionSummary struct {
	SessionID string `json:"session_id"`
	Turns     int64  `json:"turns"`
	FirstAt   string `json:"first_at,omitempty"`
	LastAt    string `json:"last_at,omitempty"`
}

type SessionTurn struct {
	RequestID   string      `json:"request_id"`
	OccurredAt  string      `json:"occurred_at"`
	StatusCode  int         `json:"status_code"`
	IsCompleted bool        `json:"is_completed"`
	Log         *RequestLog `json:"log,omitempty"`
}

func GetRequestResponse(ctx context.Context, requestID string, includeBody bool, _ int) (RequestResponse, error) {
	if !common.RequestResponseLogEnabled || common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		return RequestResponse{}, ErrRecordingDisabled
	}
	if model.LOG_DB == nil {
		return RequestResponse{}, errors.New("log database is not initialized")
	}
	var row struct {
		ID           int64
		RequestID    string
		SessionID    string
		StatusCode   int
		IsStream     bool
		IsCompleted  bool
		ResponseSize int
		CreatedAt    int64
	}
	err := model.LOG_DB.WithContext(ctx).Table("request_response_logs").
		Select("id", "request_id", "session_id", "status_code", "is_stream", "is_completed", "response_size", "created_at").
		Where("request_id = ?", requestID).Take(&row).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return RequestResponse{}, ErrNotFound
		}
		if missingTable(err) {
			return RequestResponse{}, ErrRecordingDisabled
		}
		return RequestResponse{}, err
	}
	if row.ID == 0 {
		return RequestResponse{}, ErrNotFound
	}
	result := RequestResponse{
		RequestID:    row.RequestID,
		SessionID:    row.SessionID,
		StatusCode:   row.StatusCode,
		IsStream:     row.IsStream,
		IsCompleted:  row.IsCompleted,
		ResponseSize: row.ResponseSize,
		RecordedAt:   formatUnix(row.CreatedAt),
		BodyIncluded: includeBody,
	}
	if !includeBody {
		return result, nil
	}
	requestLength := "OCTET_LENGTH(request_body)"
	responseLength := "OCTET_LENGTH(response_body)"
	if common.UsingLogDatabase(common.DatabaseTypeSQLite) {
		requestLength = "LENGTH(CAST(request_body AS BLOB))"
		responseLength = "LENGTH(CAST(response_body AS BLOB))"
	}
	var sizes struct {
		RequestSize        int
		StoredResponseSize int
	}
	if err := model.LOG_DB.WithContext(ctx).Table("request_response_logs").
		Select(requestLength+" AS request_size", responseLength+" AS stored_response_size").
		Where("request_id = ?", requestID).Take(&sizes).Error; err != nil {
		if missingTable(err) {
			return RequestResponse{}, ErrRecordingDisabled
		}
		return RequestResponse{}, err
	}
	if sizes.RequestSize > maxStoredBodyBytes {
		result.RequestBody = "[已折叠：请求正文超过安全处理上限]"
		result.Truncated = true
	} else {
		body, err := loadStoredBody(ctx, requestID, "request_body")
		if err != nil {
			return RequestResponse{}, err
		}
		if strings.HasPrefix(body, chunkMarkerPrefix) {
			restored, chunkTruncated, restoreErr := restoreChunkedBodyBounded(ctx, body)
			if restoreErr != nil {
				return RequestResponse{}, restoreErr
			}
			body = restored
			result.Truncated = result.Truncated || chunkTruncated
		}
		result.RequestBody = body
	}
	if sizes.StoredResponseSize > maxStoredBodyBytes {
		result.ResponseBody = "[已折叠：响应正文超过安全处理上限]"
		result.Truncated = true
	} else {
		body, err := loadStoredBody(ctx, requestID, "response_body")
		if err != nil {
			return RequestResponse{}, err
		}
		result.ResponseBody = body
	}
	return result, nil
}

func GetRequestResponseByTraceID(ctx context.Context, traceID string) (RequestResponse, error) {
	if !common.RequestResponseLogEnabled || common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		return RequestResponse{}, ErrRecordingDisabled
	}
	if model.LOG_DB == nil {
		return RequestResponse{}, errors.New("log database is not initialized")
	}
	query := model.LOG_DB.WithContext(ctx).Table("request_response_logs")
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		query = query.Where("(request_id = ? OR request_id LIKE ?)", traceID, clickHouseLikePattern(traceID)+"-%")
	} else {
		query = query.Where("(request_id = ? OR request_id LIKE ? ESCAPE '!')", traceID, escapeLike(traceID)+"-%")
	}
	var row struct {
		ID           int64
		RequestID    string
		SessionID    string
		StatusCode   int
		IsStream     bool
		IsCompleted  bool
		ResponseSize int
		CreatedAt    int64
	}
	if err := query.Select("id", "request_id", "session_id", "status_code", "is_stream", "is_completed", "response_size", "created_at").
		Order("created_at desc, id desc").Limit(1).Take(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return RequestResponse{}, ErrNotFound
		}
		if missingTable(err) {
			return RequestResponse{}, ErrRecordingDisabled
		}
		return RequestResponse{}, err
	}
	if row.ID == 0 {
		return RequestResponse{}, ErrNotFound
	}
	return RequestResponse{
		RequestID: row.RequestID, SessionID: row.SessionID, StatusCode: row.StatusCode,
		IsStream: row.IsStream, IsCompleted: row.IsCompleted, ResponseSize: row.ResponseSize,
		RecordedAt: formatUnix(row.CreatedAt),
	}, nil
}

func loadStoredBody(ctx context.Context, requestID, column string) (string, error) {
	var row struct{ Body string }
	if err := model.LOG_DB.WithContext(ctx).Table("request_response_logs").
		Select(column+" AS body").Where("request_id = ?", requestID).Take(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", ErrNotFound
		}
		if missingTable(err) {
			return "", ErrRecordingDisabled
		}
		return "", err
	}
	return row.Body, nil
}

func restoreChunkedBodyBounded(ctx context.Context, body string) (string, bool, error) {
	if len(body) > 64*1024 {
		return "[已折叠：分块索引超过安全处理上限]", true, nil
	}
	rawIndex, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(body, chunkMarkerPrefix))
	if err != nil || len(rawIndex) == 0 || len(rawIndex)%sha256.Size != 0 {
		return "[已折叠：分块索引非法]", true, nil
	}
	shas := make([]string, 0, len(rawIndex)/sha256.Size)
	for i := 0; i < len(rawIndex); i += sha256.Size {
		shas = append(shas, hex.EncodeToString(rawIndex[i:i+sha256.Size]))
	}
	if len(shas) > maxRestoreBodyBytes/1024 {
		return "[已折叠：分块数量超过安全处理上限]", true, nil
	}
	var chunks []model.RequestResponseChunk
	if err := model.LOG_DB.WithContext(ctx).Select("sha256", "data").Where("sha256 IN ?", shas).Find(&chunks).Error; err != nil {
		return "", false, err
	}
	bySHA := make(map[string][]byte, len(chunks))
	for i := range chunks {
		bySHA[chunks[i].Sha256] = chunks[i].Data
	}
	decoder, err := zstd.NewReader(nil, zstd.WithDecoderMaxMemory(64<<20), zstd.WithDecoderConcurrency(1))
	if err != nil {
		return "", false, err
	}
	defer decoder.Close()
	var builder bytes.Buffer
	truncated := false
	for _, sha := range shas {
		if err := ctx.Err(); err != nil {
			return "", false, err
		}
		compressed, ok := bySHA[sha]
		if !ok {
			builder.WriteString("[已缺失：分块" + sha[:8] + "]")
			truncated = true
			continue
		}
		if err := decoder.Reset(bytes.NewReader(compressed)); err != nil {
			builder.WriteString("[已缺失：分块" + sha[:8] + "]")
			truncated = true
			continue
		}
		remaining := maxRestoreBodyBytes - builder.Len()
		decoded, readErr := io.ReadAll(io.LimitReader(decoder.IOReadCloser(), int64(remaining+1)))
		if readErr != nil {
			builder.WriteString("[已缺失：分块" + sha[:8] + "]")
			truncated = true
			continue
		}
		if len(decoded) > remaining {
			return "[已折叠：还原正文超过安全处理上限]", true, nil
		}
		builder.Write(decoded)
	}
	return builder.String(), truncated, nil
}

func GetSessionSummary(ctx context.Context, sessionID string) (SessionSummary, error) {
	if !common.RequestResponseLogEnabled || common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		return SessionSummary{}, ErrRecordingDisabled
	}
	if model.LOG_DB == nil {
		return SessionSummary{}, errors.New("log database is not initialized")
	}
	var aggregate struct {
		Turns   int64
		FirstAt int64
		LastAt  int64
	}
	err := model.LOG_DB.WithContext(ctx).Table("request_response_logs").
		Select("COUNT(*) AS turns, MIN(created_at) AS first_at, MAX(created_at) AS last_at").
		Where("session_id = ?", sessionID).Scan(&aggregate).Error
	if err != nil {
		if missingTable(err) {
			return SessionSummary{}, ErrRecordingDisabled
		}
		return SessionSummary{}, err
	}
	result := SessionSummary{SessionID: sessionID, Turns: aggregate.Turns}
	if aggregate.Turns > 0 {
		result.FirstAt = formatUnix(aggregate.FirstAt)
		result.LastAt = formatUnix(aggregate.LastAt)
	}
	return result, nil
}

func ListSessionTurns(ctx context.Context, sessionID string, limit, offset int) ([]SessionTurn, int64, bool, error) {
	if !common.RequestResponseLogEnabled || common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		return nil, 0, false, ErrRecordingDisabled
	}
	if model.LOG_DB == nil {
		return nil, 0, false, errors.New("log database is not initialized")
	}
	base := model.LOG_DB.WithContext(ctx).Table("request_response_logs").Where("session_id = ?", sessionID)
	var total int64
	if err := base.Count(&total).Error; err != nil {
		if missingTable(err) {
			return nil, 0, false, ErrRecordingDisabled
		}
		return nil, 0, false, err
	}
	var rows []struct {
		RequestID    string
		CreatedAt    int64
		StatusCode   int
		IsStream     bool
		IsCompleted  bool
		ResponseSize int
	}
	if err := base.Select("request_id", "created_at", "status_code", "is_stream", "is_completed", "response_size").
		Order("created_at asc, id asc").Limit(limit + 1).Offset(offset).Scan(&rows).Error; err != nil {
		if missingTable(err) {
			return nil, 0, false, ErrRecordingDisabled
		}
		return nil, 0, false, err
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	requestIDs := make([]string, 0, len(rows))
	for _, row := range rows {
		requestIDs = append(requestIDs, row.RequestID)
	}
	logs, err := getLogsByRequestIDs(ctx, requestIDs)
	if err != nil {
		return nil, 0, false, err
	}
	logByRequest := make(map[string]RequestLog, len(logs))
	for _, log := range logs {
		logByRequest[log.RequestID] = log
	}
	turns := make([]SessionTurn, 0, len(rows))
	for _, row := range rows {
		turn := SessionTurn{RequestID: row.RequestID, OccurredAt: formatUnix(row.CreatedAt), StatusCode: row.StatusCode, IsCompleted: row.IsCompleted}
		if log, ok := logByRequest[row.RequestID]; ok {
			logCopy := log
			turn.Log = &logCopy
		}
		turns = append(turns, turn)
	}
	return turns, total, hasMore, nil
}

func getLogsByRequestIDs(ctx context.Context, requestIDs []string) ([]RequestLog, error) {
	if len(requestIDs) == 0 {
		return nil, nil
	}
	if model.LOG_DB == nil {
		return nil, errors.New("log database is not initialized")
	}
	var rows []model.Log
	if err := model.LOG_DB.WithContext(ctx).
		Select("id", "user_id", "created_at", "type", "content", "token_name", "model_name", "quota", "prompt_tokens", "completion_tokens", "use_time", "channel_id", "group", "request_id", "upstream_request_id", "other").
		Where("request_id IN ?", requestIDs).Find(&rows).Error; err != nil {
		return nil, err
	}
	logs := make([]RequestLog, 0, len(rows))
	for i := range rows {
		logs = append(logs, projectLog(&rows[i]))
	}
	if err := fillChannelNames(ctx, logs); err != nil {
		return nil, err
	}
	return logs, nil
}

func missingTable(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "no such table") ||
		strings.Contains(message, "does not exist") ||
		strings.Contains(message, "undefined table") ||
		strings.Contains(message, "unknown table")
}
