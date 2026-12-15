package mcpagent

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

const testToken = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func setupTestDatabases(t *testing.T) {
	t.Helper()
	oldDB, oldLogDB := model.DB, model.LOG_DB
	oldMainType, oldLogType := common.MainDatabaseType(), common.LogDatabaseType()
	oldRecording := common.RequestResponseLogEnabled
	oldLogDir := *common.LogDir

	mainDB, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "main.db")), &gorm.Config{})
	require.NoError(t, err)
	logDB, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "log.db")), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, mainDB.AutoMigrate(&model.Channel{}, &model.Task{}))
	require.NoError(t, logDB.AutoMigrate(&model.Log{}, &model.RequestResponseLog{}))
	model.DB, model.LOG_DB = mainDB, logDB
	common.SetDatabaseTypes(common.DatabaseTypeSQLite, common.DatabaseTypeSQLite)
	common.RequestResponseLogEnabled = true
	*common.LogDir = t.TempDir()

	t.Cleanup(func() {
		model.DB, model.LOG_DB = oldDB, oldLogDB
		common.SetDatabaseTypes(oldMainType, oldLogType)
		common.RequestResponseLogEnabled = oldRecording
		*common.LogDir = oldLogDir
		if sqlDB, dbErr := mainDB.DB(); dbErr == nil {
			_ = sqlDB.Close()
		}
		if sqlDB, dbErr := logDB.DB(); dbErr == nil {
			_ = sqlDB.Close()
		}
	})

	baseURL := "https://user:pass@example.com/v1"
	headerOverride := `{"Authorization":"Bearer header-secret"}`
	paramOverride := `{"token":"param-secret"}`
	channel := model.Channel{
		Id: 1, Type: 1, Key: "sk-channel-secret", Name: "primary", Status: common.ChannelStatusEnabled,
		BaseURL: &baseURL, HeaderOverride: &headerOverride, ParamOverride: &paramOverride,
		Models: "model-a,model-b", Group: "default", Priority: common.GetPointer[int64](10), Weight: common.GetPointer[uint](5),
	}
	require.NoError(t, mainDB.Create(&channel).Error)

	now := time.Now().Unix()
	task := model.Task{
		ID: 1, TaskID: "task-123", Platform: "test-platform", UserId: 7, Group: "default", ChannelId: 1,
		Action: "text_to_video", Status: model.TaskStatusFailure, FailReason: "failed sk-task-secret",
		SubmitTime: now - 10, StartTime: now - 5, FinishTime: now, UpdatedAt: now, Progress: "100%",
		Properties: model.Properties{Input: "private prompt input"},
		PrivateData: model.TaskPrivateData{
			Key: "sk-private-key", UpstreamTaskID: "upstream-task-123",
			Execution: &model.TaskExecutionSnapshot{RequestID: "request-12345"},
		},
		Data: []byte(`{"secret":"task-data-secret","status":"upstream-failed"}`),
	}
	require.NoError(t, mainDB.Create(&task).Error)

	logRow := model.Log{
		Id: 1, UserId: 7, CreatedAt: now, Type: model.LogTypeError, Content: "429 rate limit sk-log-secret",
		TokenName: "token-name", ModelName: "model-a", ChannelId: 1, Group: "default", RequestId: "request-12345",
		UpstreamRequestId: "upstream-123", Other: `{"task_id":"task-123","session_id":"session-123","admin_info":{"secret":"other-secret"}}`,
		PromptTokens: 11, CompletionTokens: 22, Quota: 33, UseTime: 2,
	}
	require.NoError(t, logDB.Create(&logRow).Error)
	require.NoError(t, logDB.Create(&model.RequestResponseLog{
		RequestId: "request-12345", RequestBody: `{"password":"body-secret","message":"hello"}`,
		ResponseBody: `{"token":"response-secret","message":"world"}`, StatusCode: 200,
		IsStream: false, IsCompleted: true, ResponseSize: 123, SessionId: "session-123", CreatedAt: now,
	}).Error)
}

func testConfig() Config {
	return Config{
		Enabled: true, Token: testToken, InstanceID: "node-1", KnownInstanceIDs: []string{"node-1"},
		RateLimitPerMinute: 1000, MaxConcurrency: 4, MaxResponseBytes: 1048576,
		SystemLogMaxLines: 2000, SystemLogMaxBytes: 524288, SystemLogMaxFiles: 20,
		SystemLogMaxFileBytes: 134217728, DBTimeout: 10 * time.Second,
	}
}

func newTestHTTPAgent(t *testing.T, cfg Config) (*gin.Engine, *Agent) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	agent := newAgent(cfg)
	server := newMCPServer(agent)
	engine := gin.New()
	engine.POST("/mcp/agent", gin.WrapH(agent.httpHandler(server)))
	return engine, agent
}

func postRPC(t *testing.T, engine *gin.Engine, token string, payload any) *httptest.ResponseRecorder {
	t.Helper()
	body, err := common.Marshal(payload)
	require.NoError(t, err)
	request := httptest.NewRequest(http.MethodPost, "/mcp/agent", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	return recorder
}

type toolCallWire struct {
	Result struct {
		StructuredContent Envelope `json:"structuredContent"`
		IsError           bool     `json:"isError"`
		Content           []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"result"`
	Error any `json:"error"`
}

func callToolHTTP(t *testing.T, engine *gin.Engine, token, name string, arguments any) (Envelope, bool, *httptest.ResponseRecorder) {
	t.Helper()
	recorder := postRPC(t, engine, token, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": name, "arguments": arguments},
	})
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var wire toolCallWire
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &wire), recorder.Body.String())
	require.Nil(t, wire.Error, recorder.Body.String())
	return wire.Result.StructuredContent, wire.Result.IsError, recorder
}

func decodeToolData[T any](t *testing.T, envelope Envelope) T {
	t.Helper()
	encoded, err := common.Marshal(envelope.Data)
	require.NoError(t, err)
	var result T
	require.NoError(t, common.Unmarshal(encoded, &result))
	return result
}

func containsNone(t *testing.T, value string, forbidden ...string) {
	t.Helper()
	for _, item := range forbidden {
		require.NotContains(t, value, item)
	}
}

func repeatHex(value string) string {
	return strings.Repeat(value, 64)
}
