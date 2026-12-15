package mcpagent

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/mcpagent/store"
	"github.com/QuantumNous/new-api/model"
	relaychannel "github.com/QuantumNous/new-api/relay/channel"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/service/inflight"
	"github.com/gin-gonic/gin"
	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListAndGetRequestLogs(t *testing.T) {
	setupTestDatabases(t)
	engine, _ := newTestHTTPAgent(t, testConfig())
	envelope, isError, recorder := callToolHTTP(t, engine, testToken, "list_request_logs", map[string]any{
		"window": "24h", "model": "model-a", "channel_id": 1, "log_type": "error", "limit": 20,
	})
	require.False(t, isError)
	require.Equal(t, StatusOK, envelope.Status)
	data := decodeToolData[requestLogListData](t, envelope)
	require.Len(t, data.Items, 1)
	assert.Equal(t, int64(1), data.Total)
	assert.Equal(t, "request-12345", data.Items[0].RequestID)
	assert.Equal(t, "upstream-123", data.Items[0].UpstreamRequestID)
	assert.Equal(t, "primary", data.Items[0].ChannelName)
	assert.Contains(t, data.Items[0].ErrorSummary, "已遮住")
	containsNone(t, recorder.Body.String(), "other-secret", "sk-log-secret", "admin_info")

	byID, isError, _ := callToolHTTP(t, engine, testToken, "get_request_log", map[string]any{"log_id": 1})
	require.False(t, isError)
	assert.Equal(t, StatusOK, byID.Status)
	assert.Equal(t, "request-12345", decodeToolData[store.RequestLog](t, byID).RequestID)

	byRequest, isError, _ := callToolHTTP(t, engine, testToken, "get_request_log", map[string]any{"request_id": "request-12345"})
	require.False(t, isError)
	assert.Equal(t, StatusOK, byRequest.Status)
	assert.Equal(t, "primary", decodeToolData[store.RequestLog](t, byRequest).ChannelName)

	missing, isError, _ := callToolHTTP(t, engine, testToken, "get_request_log", map[string]any{"request_id": "missing-12345"})
	assert.False(t, isError)
	assert.Equal(t, StatusNotFound, missing.Status)
}

func TestRequestLogPaginationAndResponseCap(t *testing.T) {
	setupTestDatabases(t)
	engine, _ := newTestHTTPAgent(t, testConfig())
	first, _, _ := callToolHTTP(t, engine, testToken, "list_request_logs", map[string]any{"limit": 1, "offset": 0})
	assert.Equal(t, StatusOK, first.Status)
	assert.Len(t, decodeToolData[requestLogListData](t, first).Items, 1)

	require.NoError(t, model.LOG_DB.Model(&model.Log{}).Where("id = ?", 1).Update("content", strings.Repeat("!", 5000)).Error)
	cfg := testConfig()
	cfg.MaxResponseBytes = 2048
	engine, _ = newTestHTTPAgent(t, cfg)
	limited, isError, recorder := callToolHTTP(t, engine, testToken, "list_request_logs", map[string]any{"limit": 20})
	assert.False(t, isError)
	assert.Equal(t, StatusTruncated, limited.Status)
	assert.True(t, limited.Meta.Truncated)
	assert.LessOrEqual(t, wireEnvelopeSize(&limited), cfg.MaxResponseBytes)
	assert.LessOrEqual(t, len(recorder.Body.Bytes()), cfg.MaxResponseBytes)
}

func TestRequestDiagnosisAcceptsAllFiveIdentifiers(t *testing.T) {
	setupTestDatabases(t)
	engine, _ := newTestHTTPAgent(t, testConfig())
	logID := 1
	tests := []struct {
		name string
		args map[string]any
	}{
		{name: "log_id", args: map[string]any{"log_id": logID}},
		{name: "request_id", args: map[string]any{"request_id": "request-12345"}},
		{name: "trace_id", args: map[string]any{"trace_id": "request-12345"}},
		{name: "upstream_request_id", args: map[string]any{"upstream_request_id": "upstream-123"}},
		{name: "task_id", args: map[string]any{"task_id": "task-123"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			envelope, isError, recorder := callToolHTTP(t, engine, testToken, "get_request_diagnosis", tt.args)
			require.False(t, isError, recorder.Body.String())
			require.Equal(t, StatusOK, envelope.Status, recorder.Body.String())
			data := decodeToolData[diagnosisData](t, envelope)
			require.NotNil(t, data.Request)
			assert.Equal(t, "request-12345", data.Request.RequestID)
			require.NotNil(t, data.Task)
			assert.Equal(t, "task-123", data.Task.TaskID)
			assert.NotEmpty(t, data.Timeline)
			containsNone(t, recorder.Body.String(), "other-secret", "sk-task-secret", "private prompt")
		})
	}
}

func TestRequestDiagnosisPendingFromInflightSnapshot(t *testing.T) {
	setupTestDatabases(t)
	engine, _ := newTestHTTPAgent(t, testConfig())
	requestID := "pending-12345"
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Set(common.RequestIdKey, requestID)
	record := inflight.Begin(ctx, &relaycommon.RelayInfo{OriginModelName: "model-a"})
	require.NotNil(t, record)
	t.Cleanup(func() { inflight.Finish(record, nil) })

	envelope, isError, _ := callToolHTTP(t, engine, testToken, "get_request_diagnosis", map[string]any{"request_id": requestID})
	assert.False(t, isError)
	assert.Equal(t, StatusPending, envelope.Status)
	data := decodeToolData[diagnosisData](t, envelope)
	require.NotNil(t, data.Inflight)
	assert.Equal(t, requestID, data.Inflight.RequestID)
	assert.Equal(t, 2, data.PollAfterSeconds)
}

func TestTaskAndChannelSecurityProjection(t *testing.T) {
	setupTestDatabases(t)
	engine, _ := newTestHTTPAgent(t, testConfig())
	task, isError, recorder := callToolHTTP(t, engine, testToken, "get_task", map[string]any{"task_id": "task-123"})
	require.False(t, isError)
	require.Equal(t, StatusOK, task.Status)
	taskData := decodeToolData[store.Task](t, task)
	assert.Equal(t, "upstream-task-123", taskData.UpstreamTaskID)
	assert.Equal(t, "request-12345", taskData.RequestID)
	containsNone(t, recorder.Body.String(), "sk-private-key", "task-data-secret", "private prompt", "sk-task-secret")

	channels, isError, recorder := callToolHTTP(t, engine, testToken, "list_channels", map[string]any{"status": "enabled", "limit": 20})
	require.False(t, isError)
	require.Equal(t, StatusOK, channels.Status)
	channelData := decodeToolData[channelListData](t, channels)
	require.Len(t, channelData.Items, 1)
	assert.Equal(t, "primary", channelData.Items[0].Name)
	containsNone(t, recorder.Body.String(), "sk-channel-secret", "user:pass", "header-secret", "param-secret", "base_url")

	detail, isError, recorder := callToolHTTP(t, engine, testToken, "get_channel", map[string]any{"channel_id": 1})
	require.False(t, isError)
	require.Equal(t, StatusOK, detail.Status)
	detailData := decodeToolData[channelDetailData](t, detail)
	assert.True(t, detailData.SensitiveConfig.CredentialConfigured)
	assert.True(t, detailData.SensitiveConfig.BaseURLConfigured)
	assert.True(t, detailData.SensitiveConfig.HeadersConfigured)
	assert.True(t, detailData.SensitiveConfig.ParamsConfigured)
	containsNone(t, recorder.Body.String(), "sk-channel-secret", "user:pass", "header-secret", "param-secret")
}

func TestRequestResponseDoubleSwitchAndRedaction(t *testing.T) {
	setupTestDatabases(t)
	engine, _ := newTestHTTPAgent(t, testConfig())
	metadata, isError, recorder := callToolHTTP(t, engine, testToken, "get_request_response", map[string]any{"request_id": "request-12345"})
	require.False(t, isError)
	require.Equal(t, StatusOK, metadata.Status)
	assert.NotContains(t, recorder.Body.String(), "request_body")
	assert.NotContains(t, recorder.Body.String(), "response_body")

	forbidden, isError, _ := callToolHTTP(t, engine, testToken, "get_request_response", map[string]any{"request_id": "request-12345", "include_body": true})
	assert.True(t, isError)
	assert.Equal(t, StatusForbidden, forbidden.Status)

	cfg := testConfig()
	cfg.AllowRawBody = true
	engine, _ = newTestHTTPAgent(t, cfg)
	withBody, isError, recorder := callToolHTTP(t, engine, testToken, "get_request_response", map[string]any{"request_id": "request-12345", "include_body": true})
	require.False(t, isError)
	require.Equal(t, StatusOK, withBody.Status)
	body := decodeToolData[store.RequestResponse](t, withBody)
	assert.True(t, body.BodyIncluded)
	assert.Contains(t, body.RequestBody, "已遮住")
	assert.Contains(t, body.ResponseBody, "已遮住")
	containsNone(t, recorder.Body.String(), "body-secret", "response-secret")
}

func TestRequestResponseBodyTruncationRespectsResponseCap(t *testing.T) {
	setupTestDatabases(t)
	require.NoError(t, model.LOG_DB.Model(&model.RequestResponseLog{}).Where("request_id = ?", "request-12345").Update("response_body", strings.Repeat("!", 5000)).Error)
	cfg := testConfig()
	cfg.AllowRawBody = true
	cfg.MaxResponseBytes = 2048
	engine, _ := newTestHTTPAgent(t, cfg)
	envelope, isError, recorder := callToolHTTP(t, engine, testToken, "get_request_response", map[string]any{"request_id": "request-12345", "include_body": true})
	require.False(t, isError)
	body := decodeToolData[store.RequestResponse](t, envelope)
	assert.NotEmpty(t, body.ResponseBody)
	assert.Equal(t, StatusTruncated, envelope.Status)
	assert.LessOrEqual(t, wireEnvelopeSize(&envelope), cfg.MaxResponseBytes)
	assert.LessOrEqual(t, len(recorder.Body.Bytes()), cfg.MaxResponseBytes)
}

func TestRequestResponseReturnsLargeRequestAndStreamResponse(t *testing.T) {
	setupTestDatabases(t)
	requestBody := `{"messages":[{"role":"system","content":"` + strings.Repeat("中", 30000) + `"}]}`
	responseBody := "data: " + strings.Repeat("中", 30000) + "\n\n"
	require.NoError(t, model.LOG_DB.Model(&model.RequestResponseLog{}).
		Where("request_id = ?", "request-12345").
		Updates(map[string]any{"request_body": requestBody, "response_body": responseBody, "response_size": len(responseBody)}).Error)

	cfg := testConfig()
	cfg.AllowRawBody = true
	engine, _ := newTestHTTPAgent(t, cfg)
	envelope, isError, _ := callToolHTTP(t, engine, testToken, "get_request_response", map[string]any{"request_id": "request-12345", "include_body": true})
	require.False(t, isError)
	require.Equal(t, StatusOK, envelope.Status)
	body := decodeToolData[store.RequestResponse](t, envelope)
	assert.False(t, body.Truncated)
	assert.Greater(t, len(body.RequestBody), 65536)
	assert.Greater(t, len(body.ResponseBody), 65536)
	assert.Contains(t, body.ResponseBody, "data: ")
}

func TestRequestBodyLimitCountsBytes(t *testing.T) {
	setupTestDatabases(t)
	require.NoError(t, model.LOG_DB.Model(&model.RequestResponseLog{}).Where("request_id = ?", "request-12345").Update("request_body", strings.Repeat("中", 400000)).Error)
	cfg := testConfig()
	cfg.AllowRawBody = true
	engine, _ := newTestHTTPAgent(t, cfg)
	envelope, isError, _ := callToolHTTP(t, engine, testToken, "get_request_response", map[string]any{"request_id": "request-12345", "include_body": true})
	require.False(t, isError)
	body := decodeToolData[store.RequestResponse](t, envelope)
	assert.True(t, body.Truncated)
	assert.Contains(t, body.RequestBody, "已折叠")
}

func TestRequestResponseRecordingDisabled(t *testing.T) {
	setupTestDatabases(t)
	common.RequestResponseLogEnabled = false
	engine, _ := newTestHTTPAgent(t, testConfig())
	envelope, isError, _ := callToolHTTP(t, engine, testToken, "get_request_response", map[string]any{"request_id": "request-12345"})
	assert.False(t, isError)
	assert.Equal(t, StatusRecordingDisabled, envelope.Status)
}

func TestSessionTimelineAndErrorSummary(t *testing.T) {
	setupTestDatabases(t)
	engine, _ := newTestHTTPAgent(t, testConfig())
	timeline, isError, _ := callToolHTTP(t, engine, testToken, "get_session_timeline", map[string]any{"session_id": "session-123"})
	require.False(t, isError)
	require.Equal(t, StatusOK, timeline.Status)
	timelineData := decodeToolData[sessionTimelineData](t, timeline)
	require.Len(t, timelineData.Items, 1)
	assert.Equal(t, "request-12345", timelineData.Items[0].RequestID)

	summary, isError, _ := callToolHTTP(t, engine, testToken, "get_error_summary", map[string]any{"window": "24h"})
	require.False(t, isError)
	require.Equal(t, StatusOK, summary.Status)
	summaryData := decodeToolData[errorSummaryData](t, summary)
	require.Len(t, summaryData.Groups, 1)
	assert.Equal(t, "rate_limit", summaryData.Groups[0].ErrorType)
	assert.Equal(t, 1, summaryData.Groups[0].RequestCount)
}

func TestGatewayHealthHidesConnectionDetails(t *testing.T) {
	setupTestDatabases(t)
	engine, _ := newTestHTTPAgent(t, testConfig())
	envelope, isError, recorder := callToolHTTP(t, engine, testToken, "get_gateway_health", map[string]any{})
	require.False(t, isError)
	require.Equal(t, StatusOK, envelope.Status)
	health := decodeToolData[gatewayHealthData](t, envelope)
	assert.Equal(t, "node-1", health.InstanceID)
	assert.Equal(t, "sqlite", health.MainDatabaseType)
	assert.Equal(t, CoverageSingleInstance, health.SystemLogCoverage)
	containsNone(t, recorder.Body.String(), "postgresql://", "mysql://", "Redis", "REDIS")
}

func TestListTasksFiltersAndSafeProjection(t *testing.T) {
	setupTestDatabases(t)
	engine, _ := newTestHTTPAgent(t, testConfig())
	envelope, isError, recorder := callToolHTTP(t, engine, testToken, "list_tasks", map[string]any{
		"window": "24h", "task_id": "task-123", "platform": "test-platform", "status": "FAILURE", "action": "text_to_video",
	})
	require.False(t, isError)
	require.Equal(t, StatusOK, envelope.Status)
	data := decodeToolData[taskListData](t, envelope)
	require.Len(t, data.Items, 1)
	assert.Equal(t, "failure", data.Items[0].Status)
	containsNone(t, recorder.Body.String(), "sk-private-key", "task-data-secret", "private prompt")
}

func TestQueryFailureStatus(t *testing.T) {
	setupTestDatabases(t)
	model.LOG_DB = nil
	engine, _ := newTestHTTPAgent(t, testConfig())
	envelope, isError, _ := callToolHTTP(t, engine, testToken, "list_request_logs", map[string]any{})
	assert.True(t, isError)
	assert.Equal(t, StatusQueryFailed, envelope.Status)
	assert.Equal(t, "QUERY_FAILED", envelope.Error.Code)
}

func TestInvalidToolArgumentsReturnParameterError(t *testing.T) {
	setupTestDatabases(t)
	engine, _ := newTestHTTPAgent(t, testConfig())
	envelope, isError, _ := callToolHTTP(t, engine, testToken, "list_request_logs", map[string]any{"limit": 0})
	assert.True(t, isError)
	assert.Equal(t, StatusQueryFailed, envelope.Status)
	assert.Equal(t, "INVALID_ARGUMENT", envelope.Error.Code)
}

func TestTaskArtifactsLegacyProjection(t *testing.T) {
	setupTestDatabases(t)
	require.NoError(t, model.DB.Model(&model.Task{}).Where("task_id = ?", "task-123").Updates(map[string]any{
		"status": model.TaskStatusSuccess, "fail_reason": "https://example.com/video.mp4?token=result-secret",
	}).Error)
	engine, _ := newTestHTTPAgent(t, testConfig())
	envelope, isError, recorder := callToolHTTP(t, engine, testToken, "get_task_artifacts", map[string]any{"task_id": "task-123"})
	require.False(t, isError, recorder.Body.String())
	require.Equal(t, StatusOK, envelope.Status)
	data := decodeToolData[taskArtifactsData](t, envelope)
	require.Len(t, data.Items, 1)
	assert.Equal(t, "video", data.Items[0].Key)
	containsNone(t, recorder.Body.String(), "result-secret", "sk-private-key")
}

func TestDiagnosisTraceIDPrefixAndSystemLogDefaultContext(t *testing.T) {
	setupTestDatabases(t)
	fullRequestID := "mcpfixmock2_20261206-8efbf37ac5b7"
	require.NoError(t, model.LOG_DB.Create(&model.Log{Id: 2, UserId: 7, CreatedAt: time.Now().Unix(), Type: model.LogTypeConsume, ModelName: "model-a", ChannelId: 1, RequestId: fullRequestID, Content: "ok"}).Error)
	stamp := time.Now().Format("2006/01/02 - 15:04:05")
	writeTestLog(t, *common.LogDir, "oneapi-"+time.Now().Format("20060102150405")+".log",
		"[INFO] "+stamp+" | other-request | before\n"+
			"[ERR] "+stamp+" | "+fullRequestID+" | match\n"+
			"[INFO] "+stamp+" | other-request | after\n")
	engine, _ := newTestHTTPAgent(t, testConfig())
	envelope, isError, _ := callToolHTTP(t, engine, testToken, "get_request_diagnosis", map[string]any{"trace_id": "mcpfixmock2_20261206", "include_system_logs": true})
	require.False(t, isError)
	require.Equal(t, StatusOK, envelope.Status)
	data := decodeToolData[diagnosisData](t, envelope)
	require.NotNil(t, data.Request)
	assert.Equal(t, fullRequestID, data.Request.RequestID)
	require.Len(t, data.SystemLogs, 1)
	assert.Contains(t, data.SystemLogs[0].Message, "match")
}

func TestDiagnosisSessionFromRequestResponseWithoutLog(t *testing.T) {
	setupTestDatabases(t)
	require.NoError(t, model.LOG_DB.Where("request_id = ?", "request-12345").Delete(&model.Log{}).Error)
	engine, _ := newTestHTTPAgent(t, testConfig())
	envelope, isError, _ := callToolHTTP(t, engine, testToken, "get_request_diagnosis", map[string]any{"request_id": "request-12345", "include_request_response": true})
	require.False(t, isError)
	require.Equal(t, StatusOK, envelope.Status)
	data := decodeToolData[diagnosisData](t, envelope)
	assert.Nil(t, data.Request)
	require.NotNil(t, data.RequestResponse)
	require.NotNil(t, data.Session)
	assert.Equal(t, "session-123", data.Session.SessionID)
}

func TestDiagnosisTraceIDFallsBackToRequestResponse(t *testing.T) {
	setupTestDatabases(t)
	fullRequestID := "mcpfixmock2_20261206-8efbf37ac5b7"
	require.NoError(t, model.LOG_DB.Create(&model.RequestResponseLog{RequestId: fullRequestID, SessionId: "session-trace", StatusCode: 200, IsCompleted: true, CreatedAt: time.Now().Unix()}).Error)
	engine, _ := newTestHTTPAgent(t, testConfig())
	envelope, isError, _ := callToolHTTP(t, engine, testToken, "get_request_diagnosis", map[string]any{"trace_id": "mcpfixmock2_20261206", "include_request_response": true})
	require.False(t, isError)
	require.Equal(t, StatusOK, envelope.Status)
	data := decodeToolData[diagnosisData](t, envelope)
	assert.Nil(t, data.Request)
	require.NotNil(t, data.RequestResponse)
	assert.Equal(t, fullRequestID, data.RequestResponse.RequestID)
	require.NotNil(t, data.Session)
	assert.Equal(t, "session-trace", data.Session.SessionID)
}

func TestDiagnosisIncludeRequestResponseFalseOmitsRecord(t *testing.T) {
	setupTestDatabases(t)
	engine, _ := newTestHTTPAgent(t, testConfig())
	envelope, isError, _ := callToolHTTP(t, engine, testToken, "get_request_diagnosis", map[string]any{"request_id": "request-12345"})
	require.False(t, isError)
	require.Equal(t, StatusOK, envelope.Status)
	data := decodeToolData[diagnosisData](t, envelope)
	assert.Nil(t, data.RequestResponse)
	assert.Equal(t, StatusOK, data.RequestResponseStatus)
	require.NotNil(t, data.Session)
	assert.Equal(t, "session-123", data.Session.SessionID)
}

func TestDiagnosisSystemLogUnavailableIsNotOkEmpty(t *testing.T) {
	setupTestDatabases(t)
	engine, _ := newTestHTTPAgent(t, testConfig())
	envelope, isError, _ := callToolHTTP(t, engine, testToken, "get_request_diagnosis", map[string]any{"request_id": "request-12345", "include_system_logs": true})
	assert.False(t, isError)
	assert.Equal(t, StatusLogsUnavailable, envelope.Status)
	data := decodeToolData[diagnosisData](t, envelope)
	assert.Equal(t, StatusLogsUnavailable, data.SystemLogsStatus)
	assert.Zero(t, data.ScannedFiles)
}

func TestDiagnosisPropagatesSystemLogTruncation(t *testing.T) {
	setupTestDatabases(t)
	stamp := time.Now().Format("2006/01/02 - 15:04:05")
	writeTestLog(t, *common.LogDir, "oneapi-"+time.Now().Format("20060102150405")+".log",
		"[INFO] "+stamp+" | request-12345 | one\n[INFO] "+stamp+" | request-12345 | two\n[INFO] "+stamp+" | request-12345 | three\n")
	cfg := testConfig()
	cfg.SystemLogMaxLines = 2
	engine, _ := newTestHTTPAgent(t, cfg)
	envelope, isError, _ := callToolHTTP(t, engine, testToken, "get_request_diagnosis", map[string]any{"request_id": "request-12345", "include_system_logs": true})
	require.False(t, isError)
	assert.Equal(t, StatusTruncated, envelope.Status)
	data := decodeToolData[diagnosisData](t, envelope)
	assert.Equal(t, StatusTruncated, data.SystemLogsStatus)
	assert.Equal(t, 1, data.ScannedFiles)
}

func TestNonStreamingCompletionUsesStoredValue(t *testing.T) {
	setupTestDatabases(t)
	require.NoError(t, model.LOG_DB.Model(&model.RequestResponseLog{}).Where("request_id = ?", "request-12345").Updates(map[string]any{"is_completed": false, "response_size": 123}).Error)
	engine, _ := newTestHTTPAgent(t, testConfig())
	envelope, isError, _ := callToolHTTP(t, engine, testToken, "get_request_response", map[string]any{"request_id": "request-12345"})
	require.False(t, isError)
	assert.False(t, decodeToolData[store.RequestResponse](t, envelope).IsCompleted)
}

func TestChunkedBodyBoundedRestoreAndRedaction(t *testing.T) {
	setupTestDatabases(t)
	require.NoError(t, model.LOG_DB.AutoMigrate(&model.RequestResponseChunk{}))
	raw := []byte(`{"password":"chunk-secret","message":"ok"}`)
	sum := sha256.Sum256(raw)
	sha := hex.EncodeToString(sum[:])
	encoder, err := zstd.NewWriter(nil)
	require.NoError(t, err)
	defer encoder.Close()
	require.NoError(t, model.LOG_DB.Create(&model.RequestResponseChunk{Sha256: sha, Data: encoder.EncodeAll(raw, nil), CreatedAt: time.Now().Unix()}).Error)
	marker := "cdc1:" + base64.StdEncoding.EncodeToString(sum[:])
	require.NoError(t, model.LOG_DB.Model(&model.RequestResponseLog{}).Where("request_id = ?", "request-12345").Update("request_body", marker).Error)
	cfg := testConfig()
	cfg.AllowRawBody = true
	engine, _ := newTestHTTPAgent(t, cfg)
	envelope, isError, recorder := callToolHTTP(t, engine, testToken, "get_request_response", map[string]any{"request_id": "request-12345", "include_body": true})
	require.False(t, isError, recorder.Body.String())
	body := decodeToolData[store.RequestResponse](t, envelope)
	assert.False(t, body.Truncated)
	assert.Contains(t, body.RequestBody, "已遮住")
	containsNone(t, recorder.Body.String(), "chunk-secret")
}

func TestErrorSummaryPagination(t *testing.T) {
	setupTestDatabases(t)
	for i, modelName := range []string{"model-b", "model-c"} {
		require.NoError(t, model.LOG_DB.Create(&model.Log{Id: i + 2, UserId: 7, CreatedAt: time.Now().Unix(), Type: model.LogTypeError, ModelName: modelName, ChannelId: 1, RequestId: "request-extra-" + string(rune('a'+i)), Content: "429 rate limit"}).Error)
	}
	engine, _ := newTestHTTPAgent(t, testConfig())
	envelope, isError, _ := callToolHTTP(t, engine, testToken, "get_error_summary", map[string]any{"limit": 1, "offset": 1})
	require.False(t, isError)
	data := decodeToolData[errorSummaryData](t, envelope)
	require.Len(t, data.Groups, 1)
	assert.True(t, envelope.Meta.HasMore)
	require.NotNil(t, envelope.Meta.NextOffset)
	assert.Equal(t, 2, *envelope.Meta.NextOffset)
}

func TestSingleOversizedRecordAdvancesCursor(t *testing.T) {
	setupTestDatabases(t)
	require.NoError(t, model.LOG_DB.Model(&model.Log{}).Where("id = ?", 1).Update("content", strings.Repeat("!", 5000)).Error)
	cfg := testConfig()
	cfg.MaxResponseBytes = 1800
	engine, _ := newTestHTTPAgent(t, cfg)
	envelope, isError, _ := callToolHTTP(t, engine, testToken, "list_request_logs", map[string]any{"limit": 1})
	require.False(t, isError)
	assert.Equal(t, StatusTruncated, envelope.Status)
	assert.Empty(t, decodeToolData[requestLogListData](t, envelope).Items)
	require.NotNil(t, envelope.Meta.NextOffset)
	assert.Equal(t, 1, *envelope.Meta.NextOffset)
	assert.LessOrEqual(t, wireEnvelopeSize(&envelope), cfg.MaxResponseBytes)
}

func TestClickHouseStyleEmptyPageKeepsAdvancingCursor(t *testing.T) {
	setupTestDatabases(t)
	common.SetLogDatabaseType(common.DatabaseTypeClickHouse)
	require.NoError(t, model.LOG_DB.Model(&model.Log{}).Where("id = ?", 1).Update("content", strings.Repeat("!", 5000)).Error)
	cfg := testConfig()
	cfg.MaxResponseBytes = 1800
	engine, _ := newTestHTTPAgent(t, cfg)
	envelope, isError, _ := callToolHTTP(t, engine, testToken, "list_request_logs", map[string]any{"limit": 1})
	require.False(t, isError)
	assert.Equal(t, StatusTruncated, envelope.Status)
	assert.Empty(t, decodeToolData[requestLogListData](t, envelope).Items)
	assert.NotEmpty(t, envelope.Meta.Cursor)
}

func TestClickHouseEmptyPageCursorStartsAtFirstUnreturnedRecord(t *testing.T) {
	setupTestDatabases(t)
	common.SetLogDatabaseType(common.DatabaseTypeClickHouse)
	require.NoError(t, model.LOG_DB.Model(&model.Log{}).Where("id = ?", 1).Update("content", strings.Repeat("!", 5000)).Error)
	require.NoError(t, model.LOG_DB.Create(&model.Log{
		Id: 2, UserId: 7, CreatedAt: time.Now().Unix() - 1, Type: model.LogTypeConsume,
		ModelName: "model-a", ChannelId: 1, RequestId: "request-second", Content: "ok",
	}).Error)
	cfg := testConfig()
	cfg.MaxResponseBytes = 1800
	engine, _ := newTestHTTPAgent(t, cfg)
	first, isError, _ := callToolHTTP(t, engine, testToken, "list_request_logs", map[string]any{"limit": 2})
	require.False(t, isError)
	require.Equal(t, StatusTruncated, first.Status)
	assert.Empty(t, decodeToolData[requestLogListData](t, first).Items)
	require.NotEmpty(t, first.Meta.Cursor)

	second, isError, _ := callToolHTTP(t, engine, testToken, "list_request_logs", map[string]any{"limit": 2, "cursor": first.Meta.Cursor})
	require.False(t, isError)
	require.Equal(t, StatusOK, second.Status)
	items := decodeToolData[requestLogListData](t, second).Items
	require.Len(t, items, 1)
	assert.Equal(t, "request-second", items[0].RequestID)
}

func TestErrorStatusSurvivesResponseCap(t *testing.T) {
	setupTestDatabases(t)
	cfg := testConfig()
	cfg.MaxResponseBytes = 1800
	engine, _ := newTestHTTPAgent(t, cfg)
	envelope, isError, _ := callToolHTTP(t, engine, testToken, "get_request_response", map[string]any{"request_id": "request-12345", "include_body": true})
	assert.True(t, isError)
	assert.Equal(t, StatusForbidden, envelope.Status)
}

func TestGatewayHealthEmptyVersionUsesDev(t *testing.T) {
	setupTestDatabases(t)
	oldVersion := common.Version
	common.Version = ""
	t.Cleanup(func() { common.Version = oldVersion })
	engine, _ := newTestHTTPAgent(t, testConfig())
	envelope, isError, _ := callToolHTTP(t, engine, testToken, "get_gateway_health", map[string]any{})
	require.False(t, isError)
	assert.Equal(t, "dev", decodeToolData[gatewayHealthData](t, envelope).Version)
}

func TestGetTaskUpstreamStatus(t *testing.T) {
	setupTestDatabases(t)
	engine, _ := newTestHTTPAgent(t, testConfig())
	envelope, isError, recorder := callToolHTTP(t, engine, testToken, "get_task", map[string]any{"task_id": "task-123"})
	require.False(t, isError)
	assert.Equal(t, "upstream-failed", decodeToolData[store.Task](t, envelope).UpstreamStatus)
	assert.NotContains(t, envelope.Meta.MissingFields, "upstream_status")
	containsNone(t, recorder.Body.String(), "task-data-secret")
}

func TestOnlyEndTimeUsesExplicitWindow(t *testing.T) {
	end := time.Date(2026, 12, 6, 12, 0, 0, 0, time.Local)
	tests := []struct {
		name   string
		system bool
		window string
		want   time.Duration
	}{
		{name: "数据库 7d", window: "7d", want: 7 * 24 * time.Hour},
		{name: "系统日志 24h", system: true, window: "24h", want: 24 * time.Hour},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			timeRange, _, _, err := validateCommon(CommonParams{EndTime: end.Format(time.RFC3339), Window: tt.window}, tt.system, 100, end.Add(time.Hour))
			require.NoError(t, err)
			parsedStart, err := parseISOTime(timeRange.Start)
			require.NoError(t, err)
			assert.Equal(t, tt.want, end.Sub(parsedStart))
		})
	}
}

type blockingArtifactProvider struct {
	entered chan struct{}
	release chan struct{}
}

func (p *blockingArtifactProvider) ListArtifacts(*model.Task) ([]relaychannel.TaskArtifact, error) {
	close(p.entered)
	<-p.release
	return nil, nil
}

func TestArtifactProviderCancellationReleasesCaller(t *testing.T) {
	provider := &blockingArtifactProvider{entered: make(chan struct{}), release: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := listTaskArtifactsBounded(ctx, &model.Task{}, provider)
		done <- err
	}()
	<-provider.entered
	cancel()
	assert.ErrorIs(t, <-done, context.Canceled)
	close(provider.release)
}
