package middleware

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRequestIdWithInboundDisabledMatchesLegacyBehavior(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("MCP_AGENT_ENABLED", "false")
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	ctx.Request.Header.Set("X-Request-ID", "trace-123.abc:def_01")
	ctx.Request.Header.Set("Authorization", "Bearer token-a")
	RequestIdWithInbound()(ctx)
	id := recorder.Header().Get(common.RequestIdKey)
	require.NotEmpty(t, id)
	assert.NotEqual(t, "trace-123.abc:def_01", id)
	assert.Empty(t, recorder.Header().Get("X-Request-ID"))
	assert.Empty(t, ctx.GetString(subscriptionIdempotencyKeyContextKey))
	assert.Equal(t, id, ctx.GetString(common.RequestIdKey))
	assert.Equal(t, id, ctx.Request.Context().Value(common.RequestIdKey))
}

func TestRequestIdWithInboundEnabledNamespacesTraceID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("MCP_AGENT_ENABLED", "true")
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	traceID := "trace-123.abc:def_01"
	ctx.Request.Header.Set("X-Request-ID", traceID)
	RequestIdWithInbound()(ctx)
	id := recorder.Header().Get(common.RequestIdKey)
	require.NotEmpty(t, id)
	assert.Regexp(t, regexp.MustCompile(`^`+regexp.QuoteMeta(traceID)+`-[0-9a-f]{12}$`), id)
	assert.LessOrEqual(t, len(id), 53)
	assert.Equal(t, id, recorder.Header().Get("X-Request-ID"))
	assert.Equal(t, id, ctx.GetString(common.RequestIdKey))
	assert.Equal(t, id, ctx.Request.Context().Value(common.RequestIdKey))
	assert.Empty(t, ctx.GetString(subscriptionIdempotencyKeyContextKey))
}

func TestRequestIdWithInboundRandomRequestIDAndStableSubscriptionKey(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("MCP_AGENT_ENABLED", "true")
	request := func(authorization string) (string, string) {
		recorder := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(recorder)
		ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		ctx.Request.Header.Set("X-Request-ID", "trace-stable-01")
		ctx.Request.Header.Set("Authorization", authorization)
		RequestIdWithInbound()(ctx)
		return recorder.Header().Get(common.RequestIdKey), ctx.GetString(subscriptionIdempotencyKeyContextKey)
	}
	firstID, firstKey := request("Bearer token-a")
	secondID, secondKey := request("Bearer token-a")
	assert.NotEqual(t, firstID, secondID)
	assert.Regexp(t, regexp.MustCompile(`^[0-9a-f]{64}$`), firstKey)
	assert.Equal(t, firstKey, secondKey)

	_, otherKey := request("Bearer token-b")
	assert.NotEqual(t, firstKey, otherKey)
	_, anonymousKey := request("")
	assert.Empty(t, anonymousKey)
}

func TestRequestIdWithInboundConcurrentSameTokenDoesNotCollide(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("MCP_AGENT_ENABLED", "true")
	type attempt struct {
		id  string
		key string
	}
	attempts := make(chan attempt, 2)
	release := make(chan struct{})
	engine := gin.New()
	engine.Use(RequestIdWithInbound())
	engine.POST("/", func(c *gin.Context) {
		attempts <- attempt{id: c.GetString(common.RequestIdKey), key: c.GetString(subscriptionIdempotencyKeyContextKey)}
		<-release
		c.Status(http.StatusNoContent)
	})
	serve := func() {
		request := httptest.NewRequest(http.MethodPost, "/", nil)
		request.Header.Set("X-Request-ID", "trace-concurrent-01")
		request.Header.Set("Authorization", "Bearer same-token")
		engine.ServeHTTP(httptest.NewRecorder(), request)
	}
	var workers sync.WaitGroup
	workers.Add(2)
	go func() {
		defer workers.Done()
		serve()
	}()
	go func() {
		defer workers.Done()
		serve()
	}()
	first := <-attempts
	second := <-attempts
	assert.NotEqual(t, first.id, second.id)
	assert.Equal(t, first.key, second.key)
	close(release)
	workers.Wait()

	request := httptest.NewRequest(http.MethodPost, "/", nil)
	request.Header.Set("X-Request-ID", "trace-concurrent-01")
	request.Header.Set("Authorization", "Bearer same-token")
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	assert.NotEqual(t, first.id, recorder.Header().Get(common.RequestIdKey))
	assert.NotEqual(t, second.id, recorder.Header().Get(common.RequestIdKey))
}

func TestRequestIdWithInboundEnabledRejectsInvalidTraceID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("MCP_AGENT_ENABLED", "true")
	for _, traceID := range []string{"short", "bad/id", "abcdefghijklmnopqrstuvwxyzabcdefghijklmnopq"} {
		recorder := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(recorder)
		ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		ctx.Request.Header.Set("X-Request-ID", traceID)
		ctx.Request.Header.Set("Authorization", "Bearer token-a")
		RequestIdWithInbound()(ctx)
		id := recorder.Header().Get(common.RequestIdKey)
		require.NotEmpty(t, id)
		assert.NotContains(t, id, traceID)
		assert.Equal(t, id, recorder.Header().Get("X-Request-ID"))
		assert.Empty(t, ctx.GetString(subscriptionIdempotencyKeyContextKey))
	}
}
