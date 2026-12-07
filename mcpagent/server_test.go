package mcpagent

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadConfig(t *testing.T) {
	t.Setenv("MCP_AGENT_ENABLED", "false")
	t.Setenv("MCP_AGENT_TOKEN", "bad")
	cfg, err := LoadConfig()
	require.NoError(t, err)
	assert.False(t, cfg.Enabled)

	t.Setenv("MCP_AGENT_ENABLED", "true")
	_, err = LoadConfig()
	require.Error(t, err)

	t.Setenv("MCP_AGENT_TOKEN", testToken)
	t.Setenv("MCP_AGENT_INSTANCE_ID", "node-1")
	t.Setenv("MCP_AGENT_KNOWN_INSTANCE_IDS", "node-1,node-2,node-2")
	cfg, err = LoadConfig()
	require.NoError(t, err)
	assert.True(t, cfg.Enabled)
	assert.Equal(t, []string{"node-1", "node-2"}, cfg.KnownInstanceIDs)
	assert.Equal(t, 60, cfg.RateLimitPerMinute)
	assert.Equal(t, 4, cfg.MaxConcurrency)
}

func TestRegisterDisabledDoesNotAddRoute(t *testing.T) {
	t.Setenv("MCP_AGENT_ENABLED", "false")
	engine := gin.New()
	Register(engine)
	for _, route := range engine.Routes() {
		require.NotEqual(t, "/mcp/agent", route.Path)
	}
}

func TestMCPHandshakeAndToolList(t *testing.T) {
	setupTestDatabases(t)
	engine, _ := newTestHTTPAgent(t, testConfig())
	recorder := postRPC(t, engine, testToken, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test", "version": "1"}},
	})
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	assert.Empty(t, recorder.Header().Get("Mcp-Session-Id"))
	var initialized struct {
		Result struct {
			Capabilities map[string]any `json:"capabilities"`
		} `json:"result"`
	}
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &initialized))
	assert.NotContains(t, initialized.Result.Capabilities, "resources")
	assert.NotContains(t, initialized.Result.Capabilities, "prompts")
	assert.Contains(t, initialized.Result.Capabilities, "tools")

	recorder = postRPC(t, engine, testToken, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list", "params": map[string]any{}})
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var listed struct {
		Result struct {
			Tools []struct {
				Name        string `json:"name"`
				Annotations struct {
					ReadOnlyHint bool `json:"readOnlyHint"`
				} `json:"annotations"`
			} `json:"tools"`
		} `json:"result"`
	}
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &listed))
	names := make([]string, 0, len(listed.Result.Tools))
	for _, tool := range listed.Result.Tools {
		names = append(names, tool.Name)
		assert.True(t, tool.Annotations.ReadOnlyHint, tool.Name)
	}
	sort.Strings(names)
	assert.Equal(t, []string{
		"get_channel", "get_error_summary", "get_gateway_health", "get_request_diagnosis", "get_request_log",
		"get_request_response", "get_session_timeline", "get_task", "get_task_artifacts", "list_channels",
		"list_request_logs", "list_tasks", "search_system_logs",
	}, names)
}

func TestMCPAuthenticationRejectsMissingWrongAndMalformedTokens(t *testing.T) {
	engine, _ := newTestHTTPAgent(t, testConfig())
	for _, token := range []string{"", strings.Repeat("b", 64), "abc"} {
		recorder := postRPC(t, engine, token, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": map[string]any{}})
		assert.Equal(t, http.StatusUnauthorized, recorder.Code)
		assert.Contains(t, recorder.Header().Get("WWW-Authenticate"), "Bearer")
		assert.NotContains(t, recorder.Body.String(), testToken)
	}
}

func TestMCPKeepsSDKHostProtection(t *testing.T) {
	engine, _ := newTestHTTPAgent(t, testConfig())
	body, err := common.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": map[string]any{}})
	require.NoError(t, err)
	request := httptest.NewRequest(http.MethodPost, "/mcp/agent", bytes.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+testToken)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Host = "evil.example"
	request.RemoteAddr = "127.0.0.1:1234"
	request = request.WithContext(context.WithValue(request.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 3000}))
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	assert.Equal(t, http.StatusForbidden, recorder.Code, recorder.Body.String())
}

func TestMCPRejectsUnknownParameters(t *testing.T) {
	engine, _ := newTestHTTPAgent(t, testConfig())
	recorder := postRPC(t, engine, testToken, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "get_gateway_health", "arguments": map[string]any{"bogus": "value"}},
	})
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	var wire toolCallWire
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &wire))
	assert.True(t, wire.Result.IsError)
	assert.Contains(t, wire.Result.Content[0].Text, "unexpected additional properties")
}

func TestMCPRateLimitReturnsStructuredStatus(t *testing.T) {
	cfg := testConfig()
	cfg.RateLimitPerMinute = 1
	engine, _ := newTestHTTPAgent(t, cfg)
	first, isError, _ := callToolHTTP(t, engine, testToken, "get_gateway_health", map[string]any{})
	assert.False(t, isError)
	assert.Equal(t, StatusOK, first.Status)
	second, isError, _ := callToolHTTP(t, engine, testToken, "get_gateway_health", map[string]any{})
	assert.True(t, isError)
	assert.Equal(t, StatusRateLimited, second.Status)
	assert.Positive(t, second.Meta.RetryAfter)
}

func TestMCPConcurrencyLimitAndCancellation(t *testing.T) {
	cfg := testConfig()
	cfg.MaxConcurrency = 1
	agent := newAgent(cfg)
	entered := make(chan struct{})
	release := make(chan struct{})
	firstDone := make(chan Envelope, 1)
	go func() {
		_, envelope, _ := agent.execute(context.Background(), "test", nil, func(context.Context) Envelope {
			close(entered)
			<-release
			return Envelope{Status: StatusOK, Meta: agent.newMeta(context.Background())}
		})
		firstDone <- envelope
	}()
	<-entered
	_, limited, _ := agent.execute(context.Background(), "test", nil, func(context.Context) Envelope {
		return Envelope{Status: StatusOK, Meta: agent.newMeta(context.Background())}
	})
	assert.Equal(t, StatusRateLimited, limited.Status)
	close(release)
	assert.Equal(t, StatusOK, (<-firstDone).Status)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, canceled, _ := agent.execute(ctx, "test", nil, func(context.Context) Envelope {
		return Envelope{Status: StatusOK, Meta: agent.newMeta(ctx)}
	})
	assert.Equal(t, StatusQueryFailed, canceled.Status)
	assert.Equal(t, "CONTEXT_CANCELED", canceled.Error.Code)
}

func TestMCPAuditsSchemaRejectedToolCall(t *testing.T) {
	engine, _ := newTestHTTPAgent(t, testConfig())
	oldWriter, oldErrorWriter := gin.DefaultWriter, gin.DefaultErrorWriter
	var buffer bytes.Buffer
	gin.DefaultWriter, gin.DefaultErrorWriter = &buffer, &buffer
	t.Cleanup(func() { gin.DefaultWriter, gin.DefaultErrorWriter = oldWriter, oldErrorWriter })

	postRPC(t, engine, testToken, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "get_gateway_health", "arguments": map[string]any{"bogus": "value"}},
	})
	assert.Contains(t, buffer.String(), "[MCP_AGENT_AUDIT]")
	assert.Contains(t, buffer.String(), `"status":"query_failed"`)
	assert.NotContains(t, buffer.String(), testToken)
	auditLine := buffer.String()[strings.Index(buffer.String(), "[MCP_AGENT_AUDIT]"):]
	if end := strings.Index(auditLine, "\n"); end >= 0 {
		auditLine = auditLine[:end]
	}
	jsonStart := strings.Index(auditLine, "{")
	require.NotEqual(t, -1, jsonStart)
	var entry auditEntry
	require.NoError(t, common.UnmarshalJsonStr(auditLine[jsonStart:], &entry))
	assert.Positive(t, entry.Bytes)
}

func TestMCPAuditRedactsFiltersAndNeverLogsToken(t *testing.T) {
	setupTestDatabases(t)
	engine, _ := newTestHTTPAgent(t, testConfig())
	oldWriter, oldErrorWriter := gin.DefaultWriter, gin.DefaultErrorWriter
	var buffer bytes.Buffer
	gin.DefaultWriter, gin.DefaultErrorWriter = &buffer, &buffer
	t.Cleanup(func() { gin.DefaultWriter, gin.DefaultErrorWriter = oldWriter, oldErrorWriter })

	envelope, _, _ := callToolHTTP(t, engine, testToken, "list_request_logs", map[string]any{"q": "sk-audit-secret"})
	audit := buffer.String()
	assert.Contains(t, audit, "[MCP_AGENT_AUDIT]")
	assert.Contains(t, audit, "list_request_logs")
	assert.NotContains(t, audit, "sk-audit-secret")
	assert.NotContains(t, audit, testToken)
	auditLine := audit[strings.Index(audit, "[MCP_AGENT_AUDIT]"):]
	if end := strings.Index(auditLine, "\n"); end >= 0 {
		auditLine = auditLine[:end]
	}
	jsonStart := strings.Index(auditLine, "{")
	require.NotEqual(t, -1, jsonStart)
	var entry auditEntry
	require.NoError(t, common.UnmarshalJsonStr(auditLine[jsonStart:], &entry))
	assert.Equal(t, wireEnvelopeSize(&envelope), entry.Bytes)
}
