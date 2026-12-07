package mcpagent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/mcpagent/store"
	"github.com/QuantumNous/new-api/model"
	mysqldriver "github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/clickhouse"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestStoreRealDatabaseMatrix(t *testing.T) {
	if os.Getenv("MCP_TEST_ALLOW_DESTRUCTIVE") != "true" {
		t.Skip("未设置 MCP_TEST_ALLOW_DESTRUCTIVE=true，跳过数据库矩阵")
	}
	if dsn := os.Getenv("MCP_TEST_MYSQL_DSN"); dsn != "" {
		t.Run("mysql", func(t *testing.T) {
			cfg, err := mysqldriver.ParseDSN(dsn)
			require.NoError(t, err)
			if cfg.DBName != "newapi" || os.Getenv("MCP_TEST_CONFIRM_MYSQL_ISOLATED") != "true" {
				if !strings.HasPrefix(cfg.DBName, "mcp_test_") {
					t.Fatalf("MySQL 测试库名必须在白名单内：newapi（需显式确认隔离）或 mcp_test_ 前缀，实际为 %q", cfg.DBName)
				}
			}
			testStoreOnDatabase(t, common.DatabaseTypeMySQL, mysql.Open(cfg.FormatDSN()))
		})
	}
	if dsn := os.Getenv("MCP_TEST_POSTGRES_DSN"); dsn != "" {
		t.Run("postgres", func(t *testing.T) {
			prepared, cleanup := preparePostgresTestDSN(t, dsn)
			t.Cleanup(cleanup)
			testStoreOnDatabase(t, common.DatabaseTypePostgreSQL, postgres.Open(prepared))
		})
	}
}

func testStoreOnDatabase(t *testing.T, databaseType common.DatabaseType, dialector gorm.Dialector) {
	t.Helper()
	oldDB, oldLogDB := model.DB, model.LOG_DB
	oldMainType, oldLogType := common.MainDatabaseType(), common.LogDatabaseType()
	oldRecording := common.RequestResponseLogEnabled
	db, err := gorm.Open(dialector, &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.Channel{}, &model.Task{}, &model.Log{}, &model.RequestResponseLog{}))
	model.DB, model.LOG_DB = db, db
	common.SetDatabaseTypes(databaseType, databaseType)
	common.RequestResponseLogEnabled = true
	t.Cleanup(func() {
		model.DB, model.LOG_DB = oldDB, oldLogDB
		common.SetDatabaseTypes(oldMainType, oldLogType)
		common.RequestResponseLogEnabled = oldRecording
		if sqlDB, closeErr := db.DB(); closeErr == nil {
			_ = sqlDB.Close()
		}
	})

	suffix := randomTestSuffix()
	id := time.Now().UnixNano() % 1_000_000_000
	channelID := int(id)
	modelName := "matrix-model-" + suffix
	channelName := "matrix-channel-" + suffix
	taskID := "matrix-task-" + suffix
	requestID := "matrix_request_" + suffix + "-deadbeef"
	sessionID := "matrix-session-" + suffix
	now := time.Now().Unix()
	channel := model.Channel{Id: channelID, Type: 1, Key: "matrix-secret", Name: channelName, Status: common.ChannelStatusEnabled, Models: modelName, Group: "default"}
	require.NoError(t, db.Create(&channel).Error)
	task := model.Task{ID: int64(channelID), TaskID: taskID, Platform: "matrix", UserId: 1, ChannelId: channelID, Status: model.TaskStatusSuccess, SubmitTime: now, Data: []byte(`{"status":"upstream-ready"}`), PrivateData: model.TaskPrivateData{UpstreamTaskID: "matrix-upstream-" + suffix, Execution: &model.TaskExecutionSnapshot{RequestID: requestID}}}
	require.NoError(t, db.Create(&task).Error)
	logRow := model.Log{Id: channelID, UserId: 1, CreatedAt: now, Type: model.LogTypeConsume, ModelName: modelName, ChannelId: channelID, RequestId: requestID, UpstreamRequestId: "matrix-upstream-request-" + suffix, Content: "ok"}
	require.NoError(t, db.Create(&logRow).Error)
	require.NoError(t, db.Create(&model.RequestResponseLog{RequestId: requestID, RequestBody: `{"ok":true}`, ResponseBody: `{"ok":true}`, StatusCode: 200, IsCompleted: false, ResponseSize: 11, SessionId: sessionID, CreatedAt: now}).Error)
	t.Cleanup(func() {
		_ = db.Where("request_id = ?", requestID).Delete(&model.RequestResponseLog{}).Error
		_ = db.Where("request_id = ?", requestID).Delete(&model.Log{}).Error
		_ = db.Where("task_id = ?", taskID).Delete(&model.Task{}).Error
		_ = db.Where("id = ?", channelID).Delete(&model.Channel{}).Error
	})

	ctx := context.Background()
	logs, total, hasMore, err := store.ListRequestLogs(ctx, store.LogFilter{Start: now - 60, End: now + 60, Model: modelName, Q: modelName}, 20, 0)
	require.NoError(t, err)
	assert.Equal(t, int64(1), total)
	assert.False(t, hasMore)
	require.Len(t, logs, 1)
	assert.Equal(t, channelName, logs[0].ChannelName)
	require.NotNil(t, logs[0].LogID)
	traced, err := store.GetLatestLogByTraceID(ctx, "matrix_request_"+suffix)
	require.NoError(t, err)
	assert.Equal(t, requestID, traced.RequestID)

	tasks, total, _, err := store.ListTasks(ctx, store.TaskFilter{Start: now - 60, End: now + 60, TaskID: taskID, Q: "matrix"}, 20, 0)
	require.NoError(t, err)
	assert.Equal(t, int64(1), total)
	require.Len(t, tasks, 1)
	assert.Equal(t, "matrix-upstream-"+suffix, tasks[0].UpstreamTaskID)

	channels, total, _, err := store.ListChannels(ctx, store.ChannelFilter{Q: channelName, Status: "enabled", Limit: 20})
	require.NoError(t, err)
	assert.Equal(t, int64(1), total)
	require.Len(t, channels, 1)
	assert.Equal(t, "enabled", channels[0].Status)
	assert.True(t, channels[0].CredentialConfigured)

	response, err := store.GetRequestResponse(ctx, requestID, true, 1024)
	require.NoError(t, err)
	assert.Equal(t, `{"ok":true}`, response.ResponseBody)
	assert.False(t, response.IsCompleted)

	turns, total, _, err := store.ListSessionTurns(ctx, sessionID, 20, 0)
	require.NoError(t, err)
	assert.Equal(t, int64(1), total)
	require.Len(t, turns, 1)
	assert.False(t, turns[0].IsCompleted)
}

func TestClickHouseLogQuerySmoke(t *testing.T) {
	if os.Getenv("MCP_TEST_ALLOW_DESTRUCTIVE") != "true" {
		t.Skip("未设置 MCP_TEST_ALLOW_DESTRUCTIVE=true，跳过 ClickHouse 冒烟")
	}
	dsn := os.Getenv("MCP_TEST_CLICKHOUSE_DSN")
	if dsn == "" {
		t.Skip("未配置 MCP_TEST_CLICKHOUSE_DSN")
	}
	prepared, cleanup := prepareClickHouseTestDSN(t, dsn)
	t.Cleanup(cleanup)
	oldDB, oldLogDB := model.DB, model.LOG_DB
	oldLogType := common.LogDatabaseType()
	db, err := gorm.Open(clickhouse.Open(prepared), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.Exec(`CREATE TABLE IF NOT EXISTS logs (
		id Int64, user_id Int64, created_at Int64, type Int32, content String,
		token_name String, model_name String, quota Int64, prompt_tokens Int32,
		completion_tokens Int32, use_time Int32, channel_id Int64, `+"`group`"+` String,
		request_id String, upstream_request_id String, other String
	) ENGINE=MergeTree ORDER BY (created_at, request_id)`).Error)
	model.DB, model.LOG_DB = nil, db
	common.SetLogDatabaseType(common.DatabaseTypeClickHouse)
	t.Cleanup(func() {
		model.DB, model.LOG_DB = oldDB, oldLogDB
		common.SetLogDatabaseType(oldLogType)
		if sqlDB, closeErr := db.DB(); closeErr == nil {
			_ = sqlDB.Close()
		}
	})
	now := time.Now().Unix()
	require.NoError(t, db.Exec(`INSERT INTO logs (id,user_id,created_at,type,content,token_name,model_name,quota,prompt_tokens,completion_tokens,use_time,channel_id,`+"`group`"+`,request_id,upstream_request_id,other) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		1, 1, now, model.LogTypeConsume, "ok", "", "clickhouse-model", 0, 1, 1, 1, 0, "default", "clickhouse_request_1-deadbeef", "clickhouse-upstream", "").Error)
	logs, total, hasMore, err := store.ListRequestLogs(context.Background(), store.LogFilter{Start: now - 60, End: now + 60, Model: "clickhouse-model"}, 20, 0)
	require.NoError(t, err)
	assert.Equal(t, int64(1), total)
	assert.False(t, hasMore)
	require.Len(t, logs, 1)
	assert.Equal(t, "clickhouse_request_1-deadbeef", logs[0].RequestID)
	assert.Nil(t, logs[0].LogID)
	traced, err := store.GetLatestLogByTraceID(context.Background(), "clickhouse_request_1")
	require.NoError(t, err)
	assert.Equal(t, "clickhouse_request_1-deadbeef", traced.RequestID)
	for _, suffix := range []string{"a", "b", "c"} {
		require.NoError(t, db.Exec(`INSERT INTO logs (id,user_id,created_at,type,content,token_name,model_name,quota,prompt_tokens,completion_tokens,use_time,channel_id,`+"`group`"+`,request_id,upstream_request_id,other) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			2, 1, now, model.LogTypeConsume, "page", "", "clickhouse-page", 0, 1, 1, 1, 0, "default", "clickhouse-page-"+suffix, "", "").Error)
	}
	pageCursor := ""
	seen := make([]string, 0, 3)
	for i := range 3 {
		page, _, hasMore, next, err := store.ListRequestLogsWithCursor(context.Background(), store.LogFilter{Start: now - 60, End: now + 60, Model: "clickhouse-page"}, 1, 0, pageCursor)
		require.NoError(t, err)
		require.Len(t, page, 1)
		seen = append(seen, page[0].RequestID)
		assert.Equal(t, i < 2, hasMore)
		if i < 2 {
			require.NotEmpty(t, next)
		} else {
			assert.Empty(t, next)
		}
		pageCursor = next
	}
	assert.Equal(t, []string{"clickhouse-page-c", "clickhouse-page-b", "clickhouse-page-a"}, seen)
	for range 2 {
		require.NoError(t, db.Exec(`INSERT INTO logs (id,user_id,created_at,type,content,token_name,model_name,quota,prompt_tokens,completion_tokens,use_time,channel_id,`+"`group`"+`,request_id,upstream_request_id,other) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			3, 1, now, model.LogTypeConsume, "duplicate", "", "clickhouse-duplicate", 0, 1, 1, 1, 0, "default", "clickhouse-duplicate-request", "", "").Error)
	}
	_, _, _, _, err = store.ListRequestLogsWithCursor(context.Background(), store.LogFilter{Start: now - 60, End: now + 60, Model: "clickhouse-duplicate"}, 1, 0, "")
	assert.ErrorIs(t, err, store.ErrCursorCollision)
	logID := 1
	_, _, err = store.GetRequestLog(context.Background(), &logID, "")
	assert.ErrorIs(t, err, store.ErrLogIDUnsupported)
}

func preparePostgresTestDSN(t *testing.T, dsn string) (string, func()) {
	t.Helper()
	parsed, err := url.Parse(dsn)
	require.NoError(t, err)
	admin, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	schema := "mcp_test_" + randomTestSuffix()
	require.NoError(t, admin.Exec("CREATE SCHEMA "+schema).Error)
	query := parsed.Query()
	query.Set("search_path", schema)
	parsed.RawQuery = query.Encode()
	return parsed.String(), func() {
		_ = admin.Exec("DROP SCHEMA IF EXISTS " + schema + " CASCADE").Error
		if sqlDB, closeErr := admin.DB(); closeErr == nil {
			_ = sqlDB.Close()
		}
	}
}

func prepareClickHouseTestDSN(t *testing.T, dsn string) (string, func()) {
	t.Helper()
	parsed, err := url.Parse(dsn)
	require.NoError(t, err)
	admin, err := gorm.Open(clickhouse.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	database := "mcp_test_" + randomTestSuffix()
	require.NoError(t, admin.Exec("CREATE DATABASE IF NOT EXISTS "+database).Error)
	parsed.Path = "/" + database
	return parsed.String(), func() {
		_ = admin.Exec("DROP DATABASE IF EXISTS " + database).Error
		if sqlDB, closeErr := admin.DB(); closeErr == nil {
			_ = sqlDB.Close()
		}
	}
}

func randomTestSuffix() string {
	var value [6]byte
	if _, err := rand.Read(value[:]); err != nil {
		return time.Now().Format("150405000000000")
	}
	return hex.EncodeToString(value[:])
}
