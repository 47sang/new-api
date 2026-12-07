package mcpagent

import (
	"context"

	"github.com/gin-gonic/gin"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Register 在 Web 路由兜底前装配 MCP。关闭时不注册任何路由。
func Register(router *gin.Engine) {
	cfg, err := LoadConfig()
	if err != nil {
		panic("MCP agent 配置非法：" + err.Error())
	}
	if !cfg.Enabled {
		return
	}
	agent := newAgent(cfg)
	server := newMCPServer(agent)
	router.POST("/mcp/agent", gin.WrapH(agent.httpHandler(server)))
}

func newMCPServer(agent *Agent) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "new-api-agent", Version: agentToolVersion}, &mcp.ServerOptions{
		Capabilities: &mcp.ServerCapabilities{},
		PageSize:     100,
	})
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true}

	mcp.AddTool(server, &mcp.Tool{Name: "list_request_logs", Description: "按时间、模型、渠道、用户、令牌名、分组和关联标识分页查询请求日志。", Annotations: readOnly},
		func(ctx context.Context, _ *mcp.CallToolRequest, input ListRequestLogsInput) (*mcp.CallToolResult, Envelope, error) {
			return agent.execute(ctx, "list_request_logs", input, func(ctx context.Context) Envelope { return agent.listRequestLogs(ctx, input) })
		})
	mcp.AddTool(server, &mcp.Tool{Name: "get_request_log", Description: "按日志号或网关请求号查询单条请求日志；请求号命中多条时返回最新一条。", Annotations: readOnly},
		func(ctx context.Context, _ *mcp.CallToolRequest, input GetRequestLogInput) (*mcp.CallToolResult, Envelope, error) {
			return agent.execute(ctx, "get_request_log", input, func(ctx context.Context) Envelope { return agent.getRequestLog(ctx, input) })
		})
	mcp.AddTool(server, &mcp.Tool{Name: "get_request_diagnosis", Description: "用日志号、网关请求号、上游请求号、任务号或追踪号之一汇总请求、任务、会话和系统日志证据。", Annotations: readOnly},
		func(ctx context.Context, _ *mcp.CallToolRequest, input GetRequestDiagnosisInput) (*mcp.CallToolResult, Envelope, error) {
			return agent.execute(ctx, "get_request_diagnosis", input, func(ctx context.Context) Envelope { return agent.getRequestDiagnosis(ctx, input) })
		})
	mcp.AddTool(server, &mcp.Tool{Name: "get_error_summary", Description: "按时间、模型和渠道汇总已落库错误日志的数量、影响请求和代表样例。", Annotations: readOnly},
		func(ctx context.Context, _ *mcp.CallToolRequest, input GetErrorSummaryInput) (*mcp.CallToolResult, Envelope, error) {
			return agent.execute(ctx, "get_error_summary", input, func(ctx context.Context) Envelope { return agent.getErrorSummary(ctx, input) })
		})
	mcp.AddTool(server, &mcp.Tool{Name: "get_session_timeline", Description: "按会话标识分页返回多轮请求时间线。", Annotations: readOnly},
		func(ctx context.Context, _ *mcp.CallToolRequest, input GetSessionTimelineInput) (*mcp.CallToolResult, Envelope, error) {
			return agent.execute(ctx, "get_session_timeline", input, func(ctx context.Context) Envelope { return agent.getSessionTimeline(ctx, input) })
		})
	mcp.AddTool(server, &mcp.Tool{Name: "get_request_response", Description: "查询请求响应元数据；仅在显式请求且服务端允许时返回脱敏正文。", Annotations: readOnly},
		func(ctx context.Context, _ *mcp.CallToolRequest, input GetRequestResponseInput) (*mcp.CallToolResult, Envelope, error) {
			return agent.execute(ctx, "get_request_response", input, func(ctx context.Context) Envelope { return agent.getRequestResponse(ctx, input) })
		})
	mcp.AddTool(server, &mcp.Tool{Name: "list_tasks", Description: "按时间、任务号、平台、状态、动作和渠道分页查询异步任务。", Annotations: readOnly},
		func(ctx context.Context, _ *mcp.CallToolRequest, input ListTasksInput) (*mcp.CallToolResult, Envelope, error) {
			return agent.execute(ctx, "list_tasks", input, func(ctx context.Context) Envelope { return agent.listTasks(ctx, input) })
		})
	mcp.AddTool(server, &mcp.Tool{Name: "get_task", Description: "按网关任务号查询安全任务详情、上游任务号和关联请求号。", Annotations: readOnly},
		func(ctx context.Context, _ *mcp.CallToolRequest, input GetTaskInput) (*mcp.CallToolResult, Envelope, error) {
			return agent.execute(ctx, "get_task", input, func(ctx context.Context) Envelope { return agent.getTask(ctx, input) })
		})
	mcp.AddTool(server, &mcp.Tool{Name: "get_task_artifacts", Description: "返回任务产物清单，不代理大文件内容。", Annotations: readOnly},
		func(ctx context.Context, _ *mcp.CallToolRequest, input GetTaskArtifactsInput) (*mcp.CallToolResult, Envelope, error) {
			return agent.execute(ctx, "get_task_artifacts", input, func(ctx context.Context) Envelope { return agent.getTaskArtifacts(ctx, input) })
		})
	mcp.AddTool(server, &mcp.Tool{Name: "list_channels", Description: "分页查询渠道安全摘要，不返回密钥、完整地址或覆盖配置。", Annotations: readOnly},
		func(ctx context.Context, _ *mcp.CallToolRequest, input ListChannelsInput) (*mcp.CallToolResult, Envelope, error) {
			return agent.execute(ctx, "list_channels", input, func(ctx context.Context) Envelope { return agent.listChannels(ctx, input) })
		})
	mcp.AddTool(server, &mcp.Tool{Name: "get_channel", Description: "查询单个渠道的安全运行信息和近期失败摘要。", Annotations: readOnly},
		func(ctx context.Context, _ *mcp.CallToolRequest, input GetChannelInput) (*mcp.CallToolResult, Envelope, error) {
			return agent.execute(ctx, "get_channel", input, func(ctx context.Context) Envelope { return agent.getChannel(ctx, input) })
		})
	mcp.AddTool(server, &mcp.Tool{Name: "get_gateway_health", Description: "返回网关版本、实例、数据库类型、记录开关和日志覆盖范围。", Annotations: readOnly},
		func(ctx context.Context, _ *mcp.CallToolRequest, input GetGatewayHealthInput) (*mcp.CallToolResult, Envelope, error) {
			return agent.execute(ctx, "get_gateway_health", input, func(ctx context.Context) Envelope { return agent.getGatewayHealth(ctx) })
		})
	mcp.AddTool(server, &mcp.Tool{Name: "search_system_logs", Description: "在网关日志目录内流式检索系统日志，支持级别、关联标识、模块和上下文行。", Annotations: readOnly},
		func(ctx context.Context, _ *mcp.CallToolRequest, input SearchSystemLogsInput) (*mcp.CallToolResult, Envelope, error) {
			return agent.execute(ctx, "search_system_logs", input, func(ctx context.Context) Envelope { return agent.searchSystemLogs(ctx, input) })
		})
	return server
}
