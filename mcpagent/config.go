package mcpagent

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config 保存 MCP 排障服务的运行配置。令牌只存在于进程内，不得进入日志或响应。
type Config struct {
	Enabled               bool
	Token                 string
	AllowRawBody          bool
	InstanceID            string
	KnownInstanceIDs      []string
	RateLimitPerMinute    int
	MaxConcurrency        int
	MaxResponseBytes      int
	SystemLogMaxLines     int
	SystemLogMaxBytes     int
	SystemLogMaxFiles     int
	SystemLogMaxFileBytes int
	DBTimeout             time.Duration
}

// LoadConfig 从环境变量读取配置。关闭状态不校验令牌，确保未启用时零行为变化。
func LoadConfig() (Config, error) {
	enabled, err := strconv.ParseBool(os.Getenv("MCP_AGENT_ENABLED"))
	if os.Getenv("MCP_AGENT_ENABLED") == "" {
		enabled = false
		err = nil
	}
	if err != nil {
		return Config{}, fmt.Errorf("MCP_AGENT_ENABLED 必须是布尔值")
	}
	if !enabled {
		return Config{}, nil
	}

	instanceID := strings.TrimSpace(os.Getenv("MCP_AGENT_INSTANCE_ID"))
	if instanceID == "" {
		instanceID, err = os.Hostname()
		if err != nil || strings.TrimSpace(instanceID) == "" {
			instanceID = "new-api"
		}
	}

	cfg := Config{
		Enabled:               true,
		Token:                 strings.TrimSpace(os.Getenv("MCP_AGENT_TOKEN")),
		AllowRawBody:          envBool("MCP_AGENT_ALLOW_RAW_BODY", false),
		InstanceID:            instanceID,
		KnownInstanceIDs:      splitInstanceIDs(os.Getenv("MCP_AGENT_KNOWN_INSTANCE_IDS")),
		RateLimitPerMinute:    envPositiveInt("MCP_AGENT_RATE_LIMIT_PER_MINUTE", 60),
		MaxConcurrency:        envPositiveInt("MCP_AGENT_MAX_CONCURRENCY", 4),
		MaxResponseBytes:      envPositiveInt("MCP_AGENT_MAX_RESPONSE_BYTES", 1048576),
		SystemLogMaxLines:     envPositiveInt("MCP_AGENT_SYSTEM_LOG_MAX_LINES", 2000),
		SystemLogMaxBytes:     envPositiveInt("MCP_AGENT_SYSTEM_LOG_MAX_BYTES", 524288),
		SystemLogMaxFiles:     envPositiveInt("MCP_AGENT_SYSTEM_LOG_MAX_FILES", 20),
		SystemLogMaxFileBytes: envPositiveInt("MCP_AGENT_SYSTEM_LOG_MAX_FILE_BYTES", 134217728),
		DBTimeout:             time.Duration(envPositiveInt("MCP_AGENT_DB_TIMEOUT_SECONDS", 10)) * time.Second,
	}
	if !validHexToken(cfg.Token) {
		return Config{}, fmt.Errorf("MCP_AGENT_TOKEN 必须是 64 位十六进制字符")
	}
	if cfg.SystemLogMaxLines > 2000 {
		return Config{}, fmt.Errorf("MCP_AGENT_SYSTEM_LOG_MAX_LINES 不能超过 2000")
	}
	return cfg, nil
}

func envBool(name string, fallback bool) bool {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func envPositiveInt(name string, fallback int) int {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed <= 0 {
		panic(fmt.Sprintf("%s 必须是正整数", name))
	}
	return parsed
}

func validHexToken(value string) bool {
	if len(value) != 64 {
		return false
	}
	for i := range len(value) {
		c := value[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

func splitInstanceIDs(value string) []string {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	seen := make(map[string]struct{})
	ids := make([]string, 0)
	for part := range strings.SplitSeq(value, ",") {
		id := strings.TrimSpace(part)
		if id == "" {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	return ids
}
