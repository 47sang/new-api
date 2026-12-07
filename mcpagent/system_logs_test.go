package mcpagent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeTestLog(t *testing.T, dir, name, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
}

func TestSearchSystemLogsContextRedactionAndAuditExclusion(t *testing.T) {
	setupTestDatabases(t)
	dir := *common.LogDir
	stamp := time.Now().Format("2006/01/02 - 15:04:05")
	writeTestLog(t, dir, "oneapi-"+time.Now().Format("20060102150405")+".log",
		"[INFO] "+stamp+" | request-12345 | hello sk-system-secret\n"+
			"[ERR] "+stamp+" | request-12345 | upstream failed\n"+
			"[INFO] "+stamp+" | request-12345 | [MCP_AGENT_AUDIT] should-not-count\n")
	engine, _ := newTestHTTPAgent(t, testConfig())
	envelope, isError, recorder := callToolHTTP(t, engine, testToken, "search_system_logs", map[string]any{
		"window": "24h", "request_id": "request-12345", "before": 1, "after": 1, "limit": 20,
	})
	require.False(t, isError, recorder.Body.String())
	require.Equal(t, StatusOK, envelope.Status)
	data := decodeToolData[systemLogsData](t, envelope)
	require.Len(t, data.Items, 2)
	assert.Contains(t, data.Items[0].Message, "hello")
	assert.Contains(t, data.Items[0].Message, "已遮住")
	containsNone(t, recorder.Body.String(), "sk-system-secret", "should-not-count")
}

func TestSearchSystemLogsSkipsSymlinks(t *testing.T) {
	setupTestDatabases(t)
	dir := *common.LogDir
	outside := filepath.Join(t.TempDir(), "outside.log")
	require.NoError(t, os.WriteFile(outside, []byte("outside-secret\n"), 0o600))
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "evil.log")))
	writeTestLog(t, dir, "oneapi-"+time.Now().Format("20060102150405")+".log", "inside\n")
	engine, _ := newTestHTTPAgent(t, testConfig())
	envelope, isError, recorder := callToolHTTP(t, engine, testToken, "search_system_logs", map[string]any{"q": "outside-secret"})
	require.False(t, isError)
	require.Equal(t, StatusOK, envelope.Status)
	assert.Empty(t, decodeToolData[systemLogsData](t, envelope).Items)
	containsNone(t, recorder.Body.String(), "outside-secret")
}

func TestSearchSystemLogsLineByteAndFileLimits(t *testing.T) {
	setupTestDatabases(t)
	dir := *common.LogDir
	for i := range 3 {
		writeTestLog(t, dir, fmt.Sprintf("oneapi-%s-%d.log", time.Now().Format("20060102150405"), i), "line one\nline two\nline three\n")
	}
	cfg := testConfig()
	cfg.SystemLogMaxFiles = 1
	engine, _ := newTestHTTPAgent(t, cfg)
	envelope, isError, _ := callToolHTTP(t, engine, testToken, "search_system_logs", map[string]any{"limit": 2})
	require.False(t, isError)
	assert.Equal(t, StatusTruncated, envelope.Status)
	data := decodeToolData[systemLogsData](t, envelope)
	assert.Equal(t, 1, data.ScannedFiles)
	assert.LessOrEqual(t, len(data.Items), 2)

	cfg = testConfig()
	cfg.SystemLogMaxBytes = 180
	engine, _ = newTestHTTPAgent(t, cfg)
	envelope, isError, _ = callToolHTTP(t, engine, testToken, "search_system_logs", map[string]any{"limit": 20})
	require.False(t, isError)
	assert.Equal(t, StatusTruncated, envelope.Status)
	assert.LessOrEqual(t, wireEnvelopeSize(&envelope), cfg.MaxResponseBytes)
}

func TestSearchSystemLogsUnavailableWhenNoFiles(t *testing.T) {
	setupTestDatabases(t)
	engine, _ := newTestHTTPAgent(t, testConfig())
	envelope, isError, _ := callToolHTTP(t, engine, testToken, "search_system_logs", map[string]any{})
	assert.False(t, isError)
	assert.Equal(t, StatusLogsUnavailable, envelope.Status)
}

func TestSearchSystemLogsOffset(t *testing.T) {
	setupTestDatabases(t)
	writeTestLog(t, *common.LogDir, "oneapi-"+time.Now().Format("20060102150405")+".log", "line one\nline two\nline three\nline four\nline five\n")
	engine, _ := newTestHTTPAgent(t, testConfig())
	envelope, isError, _ := callToolHTTP(t, engine, testToken, "search_system_logs", map[string]any{"limit": 2, "offset": 2})
	require.False(t, isError)
	require.Equal(t, StatusTruncated, envelope.Status)
	data := decodeToolData[systemLogsData](t, envelope)
	require.Len(t, data.Items, 2)
	assert.Contains(t, data.Items[0].Message, "line three")
	assert.Contains(t, data.Items[1].Message, "line four")
	assert.True(t, envelope.Meta.HasMore)
}

func TestSearchSystemLogsExactLimitDoesNotFalseTruncate(t *testing.T) {
	setupTestDatabases(t)
	writeTestLog(t, *common.LogDir, "oneapi-"+time.Now().Format("20060102150405")+".log", "only line\n")
	engine, _ := newTestHTTPAgent(t, testConfig())
	envelope, isError, _ := callToolHTTP(t, engine, testToken, "search_system_logs", map[string]any{"limit": 1})
	require.False(t, isError)
	assert.Equal(t, StatusOK, envelope.Status)
	assert.False(t, envelope.Meta.Truncated)
}

func TestSearchSystemLogsBeforeContextDoesNotCrowdOutMatch(t *testing.T) {
	setupTestDatabases(t)
	writeTestLog(t, *common.LogDir, "oneapi-"+time.Now().Format("20060102150405")+".log", "before one\nbefore two\nmatch\n")
	engine, _ := newTestHTTPAgent(t, testConfig())
	envelope, isError, _ := callToolHTTP(t, engine, testToken, "search_system_logs", map[string]any{"q": "match", "before": 5, "limit": 1})
	require.False(t, isError)
	data := decodeToolData[systemLogsData](t, envelope)
	require.Len(t, data.Items, 1)
	assert.Contains(t, data.Items[0].Message, "match")
}

func TestSearchSystemLogsCrossFileCursorAndTracePrefix(t *testing.T) {
	setupTestDatabases(t)
	writeTestLog(t, *common.LogDir, "oneapi-20261206120000.log", "trace-prefix-1\n")
	writeTestLog(t, *common.LogDir, "oneapi-20261206130000.log", "trace-prefix-2\n")
	engine, _ := newTestHTTPAgent(t, testConfig())
	envelope, isError, _ := callToolHTTP(t, engine, testToken, "search_system_logs", map[string]any{"q": "trace-prefix", "limit": 1, "offset": 1})
	require.False(t, isError)
	data := decodeToolData[systemLogsData](t, envelope)
	require.Len(t, data.Items, 1)
	assert.Contains(t, data.Items[0].Message, "trace-prefix-1")
}

func TestSearchSystemLogsTracePrefix(t *testing.T) {
	setupTestDatabases(t)
	writeTestLog(t, *common.LogDir, "oneapi-"+time.Now().Format("20060102150405")+".log", "request trace-abc-123-deadbeef done\n")
	engine, _ := newTestHTTPAgent(t, testConfig())
	envelope, isError, _ := callToolHTTP(t, engine, testToken, "search_system_logs", map[string]any{"request_id": "trace-abc-123"})
	require.False(t, isError)
	data := decodeToolData[systemLogsData](t, envelope)
	require.Len(t, data.Items, 1)
	assert.Contains(t, data.Items[0].Message, "trace-abc-123-deadbeef")
}

func TestSearchSystemLogsPropagatesRedactionTruncation(t *testing.T) {
	setupTestDatabases(t)
	writeTestLog(t, *common.LogDir, "oneapi-"+time.Now().Format("20060102150405")+".log", strings.Repeat("!", 5000)+"\n")
	engine, _ := newTestHTTPAgent(t, testConfig())
	envelope, isError, _ := callToolHTTP(t, engine, testToken, "search_system_logs", map[string]any{"limit": 1})
	require.False(t, isError)
	assert.Equal(t, StatusTruncated, envelope.Status)
	assert.True(t, envelope.Meta.Truncated)
}

func TestSearchSystemLogsBeforeContextCursorDoesNotRollBack(t *testing.T) {
	setupTestDatabases(t)
	writeTestLog(t, *common.LogDir, "oneapi-"+time.Now().Format("20060102150405")+".log", "before\nmatch-one\nmatch-two\n")
	engine, _ := newTestHTTPAgent(t, testConfig())
	first, isError, _ := callToolHTTP(t, engine, testToken, "search_system_logs", map[string]any{"q": "match", "before": 1, "limit": 2})
	require.False(t, isError)
	require.Equal(t, StatusTruncated, first.Status)
	require.NotEmpty(t, first.Meta.Cursor)

	second, isError, _ := callToolHTTP(t, engine, testToken, "search_system_logs", map[string]any{"q": "match", "before": 1, "limit": 2, "cursor": first.Meta.Cursor})
	require.False(t, isError)
	items := decodeToolData[systemLogsData](t, second).Items
	require.Len(t, items, 1)
	assert.Contains(t, items[0].Message, "match-two")
}

func TestSearchSystemLogsCursorReachesOlderFilesWithMaxFilesOne(t *testing.T) {
	setupTestDatabases(t)
	writeTestLog(t, *common.LogDir, "oneapi-20261206120000.log", "older-file-line\n")
	writeTestLog(t, *common.LogDir, "oneapi-20261206130000.log", "newer-file-line\n")
	cfg := testConfig()
	cfg.SystemLogMaxFiles = 1
	engine, _ := newTestHTTPAgent(t, cfg)
	first, isError, _ := callToolHTTP(t, engine, testToken, "search_system_logs", map[string]any{"limit": 1})
	require.False(t, isError)
	require.Equal(t, StatusTruncated, first.Status)
	require.NotEmpty(t, first.Meta.Cursor)
	assert.Contains(t, decodeToolData[systemLogsData](t, first).Items[0].Message, "newer-file-line")

	second, isError, _ := callToolHTTP(t, engine, testToken, "search_system_logs", map[string]any{"limit": 1, "cursor": first.Meta.Cursor})
	require.False(t, isError)
	require.Equal(t, StatusOK, second.Status)
	assert.Contains(t, decodeToolData[systemLogsData](t, second).Items[0].Message, "older-file-line")
}

func TestSearchSystemLogsCancellationStopsReading(t *testing.T) {
	setupTestDatabases(t)
	dir := *common.LogDir
	writeTestLog(t, dir, "oneapi-"+time.Now().Format("20060102150405")+".log", "line\nline\nline\n")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, _, _, _, err := readSystemLogs(ctx, dir, systemLogParams{
		Start: time.Now().Add(-time.Hour), End: time.Now(), Limit: 20, Level: "all",
		MaxFiles: 20, MaxBytes: 524288, MaxFileBytes: 134217728,
	})
	assert.ErrorIs(t, err, context.Canceled)
}

func TestSystemLogMultiInstanceCoverage(t *testing.T) {
	cfg := testConfig()
	cfg.KnownInstanceIDs = []string{"node-1", "node-2"}
	agent := newAgent(cfg)
	meta := agent.newMeta(context.Background())
	assert.Equal(t, CoverageLocalInstance, meta.Coverage)
	assert.Equal(t, []string{"node-2"}, meta.MissingNodes)

	cfg.KnownInstanceIDs = nil
	agent = newAgent(cfg)
	meta = agent.newMeta(context.Background())
	assert.Equal(t, CoverageLocalInstance, meta.Coverage)
	assert.Contains(t, meta.Warnings[0], "无法确认其他节点覆盖情况")
}
