# new-api 智能体排障 MCP 实施规范

> 状态：已批准，已实现；独立审查修复完成，SQLite/MySQL/PostgreSQL/ClickHouse 验证与隔离联调通过。
>
> 适用范围：`new-api` 服务端 MCP、关联标识、只读查询、系统日志、安全与验证。
>
> 跨仓库产品契约：Seedream `specs/41-API网关MCP/PRODUCT.md` 与 `TECH.md`。
>
> 最高约束：低侵入、可拆卸、少引用，避免合并 Fork 上游更新时产生大量冲突。

## 一、目标与边界

本功能在 `new-api` 进程内提供远程 MCP，让开发和排障智能体可以查询：

- 请求日志与错误摘要。
- 请求响应元数据；原始正文默认关闭。
- 异步任务与产物清单。
- 渠道安全信息。
- 网关运行信息。
- 系统运行日志。

本功能不提供：

- 任意 SQL、脚本执行、任意文件读取或数据库导出。
- 重试、取消、改配置、启用/停用渠道、测试渠道、清理日志、压缩数据库或发布。
- 新数据库表、迁移、写模型或后台任务。
- 对现有中继、计费、渠道选择、任务轮询和日志写入主流程的改造。

## 二、强制架构约束

### 2.1 一切业务代码进入新包

所有 MCP 代码必须位于仓库根目录的新包：

```text
mcpagent/
```

现有包不得反向导入 `mcpagent`。MCP SDK 类型、DTO、错误类型和配置类型不得泄漏到现有包。

### 2.2 现有文件只允许小范围装配

| 文件 | 唯一允许改动 |
|---|---|
| `main.go` | 全局请求号中间件由 `middleware.RequestId()` 改为 `middleware.RequestIdWithInbound()` |
| `router/main.go` | 在 Web 路由兜底前增加一行 `mcpagent.Register(router)` |
| `.env.example` | 增加 MCP 环境变量 |
| `go.mod` / `go.sum` | 增加官方 Go MCP SDK 及必要依赖 |
| `middleware/response_recorder.go` | 低冲突加法例外：仅跟踪 `Write` / `WriteString` 的写入字节数与错误，并据此修正完成态 |
| `relay/channel/task/jsplugin/adaptor.go` | 低冲突加法例外：仅新增 `ListArtifactsContext`，旧 `ListArtifacts` 委托 `context.Background()` |
| `service/billing_session.go` | 低冲突加法例外：仅将 `SubscriptionFunding.requestId` 优先取 `subscription_idempotency_key`，为空回退 `relayInfo.RequestId` |

除以上文件外，现有文件原则上不得修改。新增关联标识中间件放入新文件 `middleware/request_id_inbound.go`，不修改 `middleware/request-id.go`。上述三处加法例外于 2026-12-06 经用户明确批准，只允许新增字段/方法或等价委托，不得重写现有业务逻辑。

### 2.3 禁止触碰的模块

- `controller/` 现有文件。
- `service/` 现有文件。
- `relay/` 现有文件。
- `model/` 现有文件。
- `middleware/` 除新增文件外的现有文件。
- 计费、退款、配额、渠道选择、任务轮询、日志写入、数据库迁移。

如果实现需要修改上述文件，必须先证明无法通过新包隔离，并单独评审。不得以「复用」为名重写现有业务。

### 2.4 装配要求

- MCP 与 `new-api` 同进程启动，不新增常驻服务。
- 端点固定为 `POST /mcp/agent`。
- 使用 Streamable HTTP、无状态（stateless）模式和 JSON 响应。
- MCP 路由必须在 Web 路由兜底前注册。
- 关闭 MCP 时不注册路由，现有行为完全不变。

## 三、包结构

```text
mcpagent/
├── config.go             # 配置与令牌校验
├── register.go           # Gin 与 MCP Server 装配
├── server.go             # HTTP、鉴权、限流、审计中间件
├── schema.go             # 工具 DTO 与通用返回结构
├── redact.go             # 脱敏
├── audit.go              # 访问审计
├── diagnosis.go          # 跨标识诊断
├── logs.go               # 请求日志、错误摘要、会话时间线
├── request_response.go   # 请求响应元数据与显式正文
├── tasks.go              # 任务查询与产物投影
├── channels.go           # 渠道安全投影
├── health.go             # 运行信息
├── system_logs.go        # 系统日志检索
└── store/
    ├── logs.go
    ├── request_response.go
    ├── tasks.go
    └── channels.go
```

依赖规则：

- `mcpagent` 可依赖 `common`、`model`、`relay`、`relay/channel`、Gin、GORM 和官方 Go MCP SDK。
- 不得依赖 `controller`。
- `mcpagent/store` 只返回本包 DTO，不返回 `model.Log`、`model.Task`、`model.Channel` 或 `model.RequestResponseLog` 原对象。
- 需要复用产物投影时，在 `mcpagent/tasks.go` 内做只读投影，不为复用修改控制器。

## 四、关联标识

### 4.1 入站规则

- Seedream 发送 `X-Request-ID: <trace_id>`。
- 新中间件优先读取 `X-Request-ID`。
- 合法值必须为 8～40 个字符，仅允许字母、数字、点、下划线、冒号和连字符。
- 合法则转换为网关请求号 `<trace_id>-<随机12位十六进制>`，总长不超过 53；每次 HTTP 尝试都重新随机生成，非法或缺失则调用 `common.NewRequestId()`。
- 进程内活跃集合只用于极低概率随机碰撞的二次随机重试，不提供跨实例唯一性保证；请求结束释放。
- 存在 `Authorization` 头时，中间件额外设置 Gin context key `subscription_idempotency_key`，值为 `SHA-256(trace_id + NUL + Authorization)` 的完整 64 位十六进制；无 `Authorization` 时不设置。
- `SubscriptionFunding.requestId` 优先取 `subscription_idempotency_key`，为空回退 `relayInfo.RequestId`，从而保持订阅重试幂等而实际请求号全局唯一。
- 同时写入 Gin context、请求 context、`X-Oneapi-Request-Id` 响应头和 `X-Request-ID` 响应头。
- MCP 关闭时完全回退原有 `middleware.RequestId()` 行为：总是生成新号，且不新增 `X-Request-ID` 响应头。
- 保留 `X-Oneapi-Request-Id` 是为了兼容 Seedream 现有日志读取逻辑。

### 4.2 安全规则

- 关联标识不得参与路由、鉴权、租户或渠道选择。
- 不得信任其中携带的业务含义。
- 不得记录到 URL 查询串。
- 不得因为关联标识存在而跳过任何现有校验。

### 4.3 诊断解析

`get_request_diagnosis` 只接受一个主标识：

| 主标识 | 解析方式 |
|---|---|
| `log_id` | 查日志，取得网关请求号与上游请求号 |
| `request_id` | 查日志与请求响应记录 |
| `upstream_request_id` | 查日志，再取得网关请求号 |
| `task_id` | 查任务，从安全执行快照取得 `request_id` |
| `trace_id` | 按 `request_id = trace_id` 或 `request_id LIKE trace_id-%` 查询，命中后使用完整网关请求号 |

允许从 `Log.Other` 中仅解析 `task_id`、`session_id`，不得返回原始 `Other`。

请求日志尚未落库时，使用 `service/inflight.TakeSnapshot()` 的只读快照按请求号判断在途状态；命中返回 `pending`，未命中返回 `not_found`。不得为了判断在途而修改现有注册表。

诊断中的系统日志默认 `before=0`、`after=0`，只返回匹配行；仍保留 `truncated`、`scanned_files` 与 `logs_unavailable` 语义，无日志文件时整体返回 `logs_unavailable`，不得返回 `ok` 空列表。会话标识优先从日志安全关联字段读取，缺失时独立查询 `request_response_logs` 补齐；真实数据库错误返回 `query_failed`，不得吞成 `missing_links`。`trace_id` 未命中日志时，继续按 `trace_id-%` 前缀独立查询请求响应记录，命中则返回已有证据，未命中返回 `not_found`。`include_request_response=false` 时不返回请求响应记录对象，但仍可利用其 `session_id` 补齐会话关联并返回记录状态。

## 五、协议与鉴权

### 5.1 MCP SDK

- 使用官方 Go SDK：`github.com/modelcontextprotocol/go-sdk/mcp`。
- 使用 `mcp.NewStreamableHTTPHandler`。
- 开启 `Stateless=true`、`JSONResponse=true`、`PropagateRequestCancellation=true`。
- 保留 SDK 默认主机头与本地回环地址防护。
- 取消传播适用于 SDK 支持的 `2026-07-28` 及更新协议；旧协议版本仍受 SDK 的传播限制，不承诺旧协议客户端断开后立即取消工具执行。
- 工具使用 `mcp.AddTool`，输入输出结构由 Go 类型推断并生成 JSON Schema。
- 预期业务失败返回结构化状态；真正工具错误使用 SDK 错误结果并设置 `IsError=true`。

### 5.2 鉴权

- 请求头：`Authorization: Bearer <MCP_AGENT_TOKEN>`。
- 令牌为 64 位十六进制字符，常时间比较。
- 不复用用户会话、模型令牌或管理后台 Cookie。
- 未授权返回 HTTP 401，不进入工具处理器。
- 令牌不得写日志、审计、工具参数或响应。

### 5.3 配置

| 环境变量 | 默认值 | 说明 |
|---|---|---|
| `MCP_AGENT_ENABLED` | `false` | 总开关 |
| `MCP_AGENT_TOKEN` | 空 | 启用时必填，64 位十六进制 |
| `MCP_AGENT_ALLOW_RAW_BODY` | `false` | 允许显式查询原始正文 |
| `MCP_AGENT_INSTANCE_ID` | 主机名 | 实例标识 |
| `MCP_AGENT_KNOWN_INSTANCE_IDS` | 空 | 多实例已知节点清单 |
| `MCP_AGENT_RATE_LIMIT_PER_MINUTE` | `60` | 单实例、单令牌每分钟上限 |
| `MCP_AGENT_MAX_CONCURRENCY` | `4` | 单实例同时执行的工具调用上限 |
| `MCP_AGENT_MAX_RESPONSE_BYTES` | `1048576` | 响应 1 MiB |
| `MCP_AGENT_SYSTEM_LOG_MAX_LINES` | `2000` | 系统日志行数上限 |
| `MCP_AGENT_SYSTEM_LOG_MAX_BYTES` | `524288` | 系统日志返回 512 KiB |
| `MCP_AGENT_SYSTEM_LOG_MAX_FILES` | `20` | 单次扫描文件数上限 |
| `MCP_AGENT_SYSTEM_LOG_MAX_FILE_BYTES` | `134217728` | 单文件扫描 128 MiB |
| `MCP_AGENT_DB_TIMEOUT_SECONDS` | `10` | 数据库查询超时 |

启用但令牌非法时启动失败；未启用时不注册路由。

## 六、工具清单

工具名称固定，不得增删写操作：

1. `list_request_logs`
2. `get_request_log`
3. `get_request_diagnosis`
4. `get_error_summary`
5. `get_session_timeline`
6. `get_request_response`
7. `list_tasks`
8. `get_task`
9. `get_task_artifacts`
10. `list_channels`
11. `get_channel`
12. `get_gateway_health`
13. `search_system_logs`

### 6.1 通用参数

| 参数 | 类型 | 默认值 | 约束 |
|---|---|---|---|
| `window` | 字符串 | `24h` | 数据库：`1h` / `24h` / `7d`；系统日志：`1h` / `24h` |
| `start_time` | 字符串 | 空 | ISO 8601，覆盖 `window` |
| `end_time` | 字符串 | 空 | ISO 8601，不早于开始时间；仅传 `end_time` 时按 `window` 向前回推开始时间 |
| `limit` | 整数 | `20` | 1～100；系统日志 1～2000 |
| `offset` | 整数 | `0` | 不小于 0 |
| `q` | 字符串 | 空 | 最长 200 字 |

### 6.2 工具输入

| 工具 | 输入 |
|---|---|
| `list_request_logs` | 通用参数、`model`、`channel_id`、`user_id`、`token_name`、`group`、`log_type`、`request_id`、`upstream_request_id`、`cursor` |
| `get_request_log` | `log_id` 或 `request_id`，二选一 |
| `get_request_diagnosis` | `trace_id` / `request_id` / `upstream_request_id` / `task_id` / `log_id` 五选一、`include_system_logs`、`include_request_response` |
| `get_error_summary` | 通用参数、`model`、`channel_id` |
| `get_session_timeline` | `session_id`、`limit`、`offset` |
| `get_request_response` | `request_id`、`include_body` |
| `list_tasks` | 通用参数、`task_id`、`platform`、`status`、`action`、`channel_id` |
| `get_task` | `task_id` |
| `get_task_artifacts` | `task_id` |
| `list_channels` | `q`、`type`、`status`、`group`、`model`、`limit`、`offset` |
| `get_channel` | `channel_id` |
| `get_gateway_health` | 无 |
| `search_system_logs` | 通用参数、`level`、`request_id`、`upstream_request_id`、`task_id`、`module`、`before`、`after`、`cursor` |

枚举映射：

- `log_type`：`all` / `topup` / `consume` / `manage` / `system` / `error` / `refund` / `login`，映射现有日志类型常量；`all` 表示不过滤。
- 任务 `status`：`not_start` / `submitted` / `queued` / `in_progress` / `failure` / `success` / `unknown`，输入不区分大小写。
- 渠道 `status`：`all` / `enabled` / `disabled`。
- 系统日志 `level`：`all` / `debug` / `info` / `warn` / `error` / `fatal`，输入不区分大小写。
- `platform`、`action`、`module` 最长 64 个字符，不得拼接到 SQL 标识符。

分页补充：

- `get_error_summary` 对错误分组应用 `limit` 与 `offset`，存在后续分组时返回 `next_offset`。
- `search_system_logs` 的 `offset` 作用于跨文件合并后的有序结果；达到行数或字节上限时继续探测是否还有下一条可返回记录，恰好等于上限且无后续记录时不误报截断。
- `list_request_logs` 在 ClickHouse 使用稳定键集游标，游标携带完整排序元组 `created_at + request_id`；传入 `cursor` 后忽略 `offset`，避免并发写入导致重复或漏行。若检测到重复排序元组，明确返回 `query_failed` / `CURSOR_COLLISION`，不静默分页。
- 系统日志游标携带文件名、行号与文件完成标记；`MaxFiles=1` 时可通过连续游标到达更旧文件。
- 单条记录过大导致本页被缩为空时，`next_offset` 必须至少前进 1，避免分页死循环。

### 6.3 通用返回

```json
{
  "status": "ok",
  "data": {},
  "meta": {
    "request_id": "mcp-call-request-id",
    "time_range": {
      "start": "2026-12-06T00:00:00+08:00",
      "end": "2026-12-07T00:00:00+08:00"
    },
    "count": 1,
    "has_more": false,
    "truncated": false,
    "sources": ["logs"],
    "redacted": true,
    "missing_fields": [],
    "missing_links": [],
    "instance_id": "new-api-1",
    "coverage": "single_instance",
    "missing_nodes": []
  }
}
```

状态枚举：

- `ok`
- `pending`
- `not_found`
- `recording_disabled`
- `logs_unavailable`
- `truncated`
- `query_failed`
- `unauthorized`
- `forbidden`
- `rate_limited`

`not_found`、`recording_disabled`、`logs_unavailable`、`truncated` 不属于工具错误；`query_failed`、`forbidden`、`rate_limited` 设置 `IsError=true`；`unauthorized` 在 HTTP 层返回 401。

响应字节上限按最终 MCP 线报文计算：按 SDK 实际写入 `structuredContent` 与文本 `content` 的 JSON-RPC 外形估算，包含文本 content 的二次转义与协议开销，审计字节数使用同一口径。超限不得把 `query_failed`、`forbidden` 或 `rate_limited` 改写成 `truncated`，必须保留错误状态与 `IsError=true`。

## 七、数据访问

### 7.1 SQLite 纪律

- 只使用网关进程内的 `model.DB` 与 `model.LOG_DB`。
- 不得新开 SQLite 连接、复制数据库文件、使用 `immutable=1` 或关闭锁。
- 不得执行 `VACUUM`、检查点、清理、删除或任何写操作。
- 所有查询使用 context 超时和 `GORM.WithContext`。
- MCP 查询失败不得影响业务事务、计费、任务或日志写入。

### 7.2 查询实现

- 优先显式选择安全字段，避免加载敏感大字段。
- 请求日志使用 `LOG_DB`，任务和渠道使用 `DB`。
- 需要精确超时和字段投影时，在 `mcpagent/store` 内写只读 GORM 查询，不修改 `model`。
- 原始 SQL 默认禁止；确需使用时必须参数化，并覆盖 SQLite、MySQL、PostgreSQL。
- ClickHouse 日志库只支持现有日志表查询；请求响应表不存在时返回 `recording_disabled`。

### 7.3 安全投影

请求日志只返回：

- 日志号、网关请求号、上游请求号、时间、模型、渠道号、渠道名、用户号、令牌名、日志类型、耗时、输入/输出令牌数、配额、脱敏错误摘要。

任务只返回：

- 任务号、上游任务号、平台、状态、进度、失败原因、渠道号、用户号、分组、动作、提交/开始/完成/更新时间、请求号、产物摘要。

任务详情额外返回可安全提取的上游状态；无法取得时在 `missing_fields` 中写明 `upstream_status`。产物插件调用优先使用 `ListArtifactsContext(ctx, task)`，取消可传到插件；旧 `ListArtifacts` 委托 `context.Background()` 保持兼容。MCP 外层仍保留有界 goroutine 兜底，取消或超时立即释放调用方并发槽。

渠道只返回：

- 渠道号、名称、类型、状态、分组、模型、优先级、权重、响应时间、测试时间。

禁止返回：

- `Log.Other` 原对象。
- `Task.PrivateData`、`Task.Data`、`Properties.Input`。
- `Channel.Key`、完整 `BaseURL`、`HeaderOverride`、`ParamOverride`。
- 请求正文、响应正文、渠道凭据和上游凭据。

ClickHouse 日志库不提供可跨查询稳定使用的 `log_id`，投影时省略该字段；按 `log_id` 查询 ClickHouse 必须明确返回不支持，不得伪造 `log_id=0`。

## 八、请求响应

- 默认只返回元数据：请求号、状态码、是否流式、是否完成、响应大小、记录时间。
- 只有 `include_body=true` 且 `MCP_AGENT_ALLOW_RAW_BODY=true` 时才读取并返回正文。
- 普通日志与错误摘要仍保持 4 KiB 上限；请求/响应正文（JSON 与 SSE 文本）上限为 1 MiB，超出时返回 `truncated=true`。
- 正文先在有界上限内完整读取并脱敏，再按 UTF-8 字节边界截断；严禁先在数据库截断再脱敏。
- 正文大小按数据库字节函数计算：SQLite 使用 `LENGTH(CAST(... AS BLOB))`，MySQL/PostgreSQL 使用 `OCTET_LENGTH`；`include_body=false` 不计算正文长度。
- 超过安全处理上限的正文直接折叠，不加载完整大字段；分块正文先有界还原，完整还原不标记截断，仅缺失、非法或超限时标记。
- JSON 脱敏保留 `json.Number` 与 `json.RawMessage` 的数字文本，避免大整数精度损失；未闭合 JSON 敏感字段按文本规则遮住。
- 文本或嵌套 JSON 字段发生截断时，必须把 `truncated=true` 传播到工具元数据。
- 完成态以现有响应记录器为准：非流式要求 handler 正常返回且 `Write` / `WriteString` 无写错，流式同时结合 context 取消；MCP 忠实返回存储值，不再做 `2xx + size > 0` 推断。
- Base64、内联图片、文件内容和超大工具参数默认折叠。
- 记录不存在、已清理、ClickHouse 未建表或功能未开启时返回明确状态。

## 九、系统日志

### 9.1 范围

- 只读取 `common.LogDir` 下的 `.log` 文件。
- 不接受调用者传入路径、文件名或通配符。
- 跳过符号链接，真实路径必须位于日志目录内。
- 文件状态读取或真实路径解析失败必须写入警告；无法返回任何日志时统一返回 `logs_unavailable`，不得静默跳过。

### 9.2 策略

- 流式逐行读取，不整文件加载。
- 按文件名时间戳、文件修改时间和行内时间过滤。
- 单次最多 20 个文件、每文件最多 128 MiB。
- 单次最多返回 2000 行或 512 KiB。
- 前后上下文各最多 20 行。
- 匹配行优先于前文上下文占用返回名额；跨文件结果按文件名与行号稳定排序后应用游标。
- 开启 `before` 上下文时，游标位置取本页已返回的最大行号，不得回退到匹配行之前。
- 客户端取消时停止读取。
- 超限、轮转、删除、权限不足必须返回截断或 `logs_unavailable`。

### 9.3 多实例

- 单实例返回 `coverage="single_instance"`。
- 多实例返回 `coverage="local_instance"`。
- 配置已知节点清单时，`missing_nodes` 列出未覆盖节点。
- 未配置节点清单时返回警告，不得声称全集群完整。

## 十、脱敏与审计

### 10.1 脱敏

必须处理：

- `Authorization`、`X-Api-Key`、`Cookie`、`Set-Cookie`。
- `ark-`、`sk-` 等密钥形态。
- URL 令牌、密码、签名参数。
- 数据库连接串口令。
- 密码、验证码、手机号、令牌字段，以及 `verification_code`、`verificationCode`、`captcha`、`otp`、`sms_code` 等验证码字段。
- JSON 敏感键：`password`、`token`、`api_key`、`secret`、`authorization`、`cookie`。
- Base64、内联图片和超大工具参数。

无法安全脱敏时整行或整字段替换为「已遮住」。

### 10.2 审计

- 前缀：`[MCP_AGENT_AUDIT]`。
- 记录调用者、工具名、脱敏筛选条件、时间范围、结果数量、返回字节数、耗时、状态、实例标识。
- 不记录令牌、原始正文、完整请求头和完整响应。
- 审计失败只记录系统错误，不改变工具结果。

SDK 在工具参数 schema 校验前会暴露请求摘要但不进入工具处理器；实现会为这类拒绝请求补写审计。受 SDK 调用顺序限制，schema 拒绝请求不进入工具限流计数器，避免在 `mcpagent` 内复制协议解析器；正常工具调用仍执行限流。

## 十一、JSON 与代码规范

- 根模块 JSON 编解码必须使用 `common.Marshal`、`common.Unmarshal`、`common.DecodeJson` 等包装函数，禁止直接调用 `encoding/json`。
- 新代码使用 `any`、`strings.Cut` 等现代 Go 约定。
- 修改后的 Go 文件必须 `gofmt`。
- 工具描述使用简体中文；状态码使用稳定英文枚举。
- 服务器日志行仍遵循现有英文日志与 `common.LogText` 规范。

## 十二、测试要求

### 12.1 协议与安全

- MCP 握手与工具清单。
- 无资源、无提示词、无写工具。
- 令牌缺失、错误、格式非法均 401。
- 限流、超时、取消、审计。
- 原始正文默认关闭，双开关行为正确。

### 12.2 功能

- 五种诊断主标识。
- 请求日志筛选、分页、空结果、截断和查询失败。
- 请求响应记录状态。
- 任务安全投影与产物清单。
- 渠道安全投影。
- 系统日志目录限制、轮转、符号链接、行数与字节上限。
- 多实例覆盖范围与缺失节点。

### 12.3 数据库兼容性

必须使用真实 SQLite、MySQL、PostgreSQL 实例验证：

- 查询、分页、时间过滤、参数绑定。
- 安全字段投影。
- 请求日志与主库分离场景。
- 关闭 MCP 时现有行为不变。

ClickHouse 日志查询单独冒烟；无法运行时明确记录阻塞，不得声称完成。

### 12.4 合并兼容验收

- `git diff` 中现有文件只出现允许的装配改动。
- `mcpagent/` 可独立删除；删除后需还原两处装配行、三处白名单加法例外和依赖即可恢复上游形态。
- 关闭 MCP 时，现有 API、中继、任务、计费和日志测试全部通过。

### 12.5 实现与验证记录（2026-12-06）

- 13 个只读工具、Streamable HTTP 无状态 JSON 响应、Bearer 鉴权、限流/并发/超时、审计与脱敏均已实现。
- 官方 Go SDK 固定为 `github.com/modelcontextprotocol/go-sdk v1.9.0`。
- 独立审查修复已覆盖：请求号命名空间与每次随机、独立订阅幂等键、验证码脱敏、正文先脱敏后字节截断、数字保真、分块有界还原、线报文预算、产物上下文取消、诊断会话补齐、ClickHouse 日志号省略与唯一键集游标、系统日志跨文件游标与截断探测、错误摘要分页、空页游标前进、空版本回退和任务上游状态。
- 经明确批准的三处低冲突加法例外已落地：响应记录器跟踪真实写入错误；插件适配器新增 `ListArtifactsContext`；订阅构造优先使用独立幂等键。
- `go test ./mcpagent/... ./middleware ./router ./relay/channel/task/jsplugin` 通过；定向 `go test -race` 通过。
- 真实数据库矩阵通过：SQLite（独立主库/日志库）、MySQL 8.4.13、PostgreSQL 18.4；ClickHouse 25.8.33.6 日志查询冒烟通过。
- 数据库矩阵仅使用显式隔离确认：PostgreSQL 与 ClickHouse 创建随机测试模式/数据库，MySQL 仅允许白名单专用库并生成唯一测试数据，不清理共享表。
- 尚未部署到测试服务器，Seedream 到网关的真实端到端联调仍待执行。

## 十三、实施顺序

1. 新建 `mcpagent/` 骨架、配置、通用 DTO、鉴权、限流、审计。
2. 实现请求日志、诊断、错误摘要和会话时间线。
3. 实现请求响应、任务、产物和渠道。
4. 实现系统日志与多实例覆盖声明。
5. 新增关联标识中间件并完成两处装配。
6. 完成三数据库验证、协议测试和真实联调。
7. 更新本规范与 Seedream 规格，确保契约一致。

## 十四、完成定义

只有满足以下条件才算完成：

- 所有 13 个工具可用，且没有任何写工具。
- 关联标识可从 Seedream 一路传到网关日志、任务和系统日志。
- 外部进程不再直接读取或复制生产 SQLite。
- 原始正文、渠道密钥、任务私有数据和日志私有字段不会返回。
- 系统日志的缺失、截断和多实例覆盖范围明确可见。
- SQLite、MySQL、PostgreSQL 验证通过。
- 现有文件改动严格限制在允许清单内。
- 本规范与 Seedream `specs/41-API网关MCP` 保持一致。
