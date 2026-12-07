package mcpagent

import (
	"context"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
)

type gatewayHealthData struct {
	Version                      string   `json:"version"`
	InstanceID                   string   `json:"instance_id"`
	MainDatabaseType             string   `json:"main_database_type"`
	LogDatabaseType              string   `json:"log_database_type"`
	RequestResponseEnabled       bool     `json:"request_response_enabled"`
	RequestResponseRetentionDays int      `json:"request_response_retention_days"`
	SystemLogCoverage            string   `json:"system_log_coverage"`
	MissingNodes                 []string `json:"missing_nodes"`
	ToolVersion                  string   `json:"tool_version"`
}

func (a *Agent) getGatewayHealth(ctx context.Context) Envelope {
	meta := a.newMeta(ctx)
	meta.Count = 1
	now := time.Now()
	meta.TimeRange = &TimeRange{Start: formatTime(now), End: formatTime(now)}
	version := common.Version
	if strings.TrimSpace(version) == "" {
		version = "dev"
	}
	return Envelope{Status: StatusOK, Data: gatewayHealthData{
		Version:                      version,
		InstanceID:                   a.cfg.InstanceID,
		MainDatabaseType:             string(common.MainDatabaseType()),
		LogDatabaseType:              string(common.LogDatabaseType()),
		RequestResponseEnabled:       common.RequestResponseLogEnabled,
		RequestResponseRetentionDays: common.RequestResponseLogRetentionDays,
		SystemLogCoverage:            meta.Coverage,
		MissingNodes:                 meta.MissingNodes,
		ToolVersion:                  agentToolVersion,
	}, Meta: meta}
}
