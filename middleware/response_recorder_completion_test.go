package middleware

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

type savedResponse struct {
	isCompleted  bool
	responseSize int
	statusCode   int
}

type failingResponseWriter struct {
	gin.ResponseWriter
}

func (w *failingResponseWriter) Write([]byte) (int, error) {
	return 0, errors.New("write failed")
}

func (w *failingResponseWriter) WriteString(string) (int, error) {
	return 0, errors.New("write failed")
}

func TestResponseRecorderMiddlewareCompletionTracksHandlerAndWriteResult(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldEnabled := common.RequestResponseLogEnabled
	common.RequestResponseLogEnabled = true
	t.Cleanup(func() { common.RequestResponseLogEnabled = oldEnabled })

	tests := []struct {
		name      string
		failWrite bool
		stream    bool
		cancel    bool
		completed bool
	}{
		{name: "非流式正常写完", completed: true},
		{name: "非流式写完成后取消上下文", cancel: true, completed: true},
		{name: "非流式写失败", failWrite: true, completed: false},
		{name: "流式上下文取消", stream: true, cancel: true, completed: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			saved := make(chan savedResponse, 1)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			engine := gin.New()
			engine.Use(func(c *gin.Context) {
				c.Set(common.RequestIdKey, "request-recorder-test")
				if tt.failWrite {
					c.Writer = &failingResponseWriter{ResponseWriter: c.Writer}
				}
				c.Next()
			})
			engine.Use(ResponseRecorderMiddleware(func(_ string, _ string, _ string, _ bool, isCompleted bool, responseSize int, statusCode int) {
				saved <- savedResponse{isCompleted: isCompleted, responseSize: responseSize, statusCode: statusCode}
			}))
			engine.GET("/", func(c *gin.Context) {
				if tt.stream {
					c.Header("Content-Type", "text/event-stream")
				}
				c.String(http.StatusOK, "payload")
				if tt.cancel {
					cancel()
				}
			})

			request := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)
			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, request)
			if tt.cancel {
				cancel()
			}
			select {
			case result := <-saved:
				assert.Equal(t, tt.completed, result.isCompleted)
				assert.Equal(t, http.StatusOK, result.statusCode)
				if tt.failWrite {
					assert.Zero(t, result.responseSize)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("未收到请求响应保存结果")
			}
		})
	}
}
