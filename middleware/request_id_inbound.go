package middleware

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strconv"
	"sync"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
)

const subscriptionIdempotencyKeyContextKey = "subscription_idempotency_key"

var activeRequestIDs = struct {
	sync.Mutex
	ids map[string]struct{}
}{ids: make(map[string]struct{})}

// RequestIdWithInbound 在 MCP 启用时为每次 HTTP 尝试生成随机网关请求号，
// 并把稳定的订阅幂等键独立写入 Gin context。关闭 MCP 时完全沿用原有 RequestId 行为。
func RequestIdWithInbound() func(c *gin.Context) {
	return func(c *gin.Context) {
		if !mcpAgentEnabled() {
			RequestId()(c)
			return
		}
		traceID := c.GetHeader("X-Request-ID")
		authorization := c.GetHeader("Authorization")
		id := common.NewRequestId()
		if validInboundRequestID(traceID) {
			id = traceID + "-" + requestIDSuffix()
		}
		id = reserveRequestID(id, traceID)
		defer releaseRequestID(id)
		c.Set(common.RequestIdKey, id)
		if validInboundRequestID(traceID) && authorization != "" {
			c.Set(subscriptionIdempotencyKeyContextKey, subscriptionIdempotencyKey(traceID, authorization))
		}
		ctx := context.WithValue(c.Request.Context(), common.RequestIdKey, id)
		c.Request = c.Request.WithContext(ctx)
		c.Header(common.RequestIdKey, id)
		c.Header("X-Request-ID", id)
		c.Next()
	}
}

func mcpAgentEnabled() bool {
	enabled, err := strconv.ParseBool(os.Getenv("MCP_AGENT_ENABLED"))
	return err == nil && enabled
}

func reserveRequestID(base, traceID string) string {
	activeRequestIDs.Lock()
	defer activeRequestIDs.Unlock()
	for {
		if _, exists := activeRequestIDs.ids[base]; !exists {
			activeRequestIDs.ids[base] = struct{}{}
			return base
		}
		if traceID != "" {
			base = traceID + "-" + requestIDSuffix()
		} else {
			base = common.NewRequestId()
		}
	}
}

func releaseRequestID(id string) {
	activeRequestIDs.Lock()
	delete(activeRequestIDs.ids, id)
	activeRequestIDs.Unlock()
}

func requestIDSuffix() string {
	var random [6]byte
	if _, err := rand.Read(random[:]); err == nil {
		return hex.EncodeToString(random[:])
	}
	sum := sha256.Sum256([]byte(common.NewRequestId()))
	return hex.EncodeToString(sum[:6])
}

func subscriptionIdempotencyKey(traceID, authorization string) string {
	sum := sha256.Sum256([]byte(traceID + "\x00" + authorization))
	return hex.EncodeToString(sum[:])
}

func validInboundRequestID(value string) bool {
	if len(value) < 8 || len(value) > 40 {
		return false
	}
	for i := range len(value) {
		ch := value[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') {
			continue
		}
		switch ch {
		case '.', '_', ':', '-':
		default:
			return false
		}
	}
	return true
}
