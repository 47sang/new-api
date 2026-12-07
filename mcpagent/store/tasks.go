package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"gorm.io/gorm"
)

type Task struct {
	ID             int64  `json:"id"`
	TaskID         string `json:"task_id"`
	UpstreamTaskID string `json:"upstream_task_id,omitempty"`
	Platform       string `json:"platform"`
	Status         string `json:"status"`
	UpstreamStatus string `json:"upstream_status,omitempty"`
	Progress       string `json:"progress,omitempty"`
	FailReason     string `json:"fail_reason,omitempty"`
	ChannelID      int    `json:"channel_id"`
	UserID         int    `json:"user_id"`
	Group          string `json:"group,omitempty"`
	Action         string `json:"action,omitempty"`
	SubmittedAt    string `json:"submitted_at"`
	StartedAt      string `json:"started_at,omitempty"`
	CompletedAt    string `json:"completed_at,omitempty"`
	UpdatedAt      string `json:"updated_at,omitempty"`
	RequestID      string `json:"request_id,omitempty"`
}

type TaskFilter struct {
	Start     int64
	End       int64
	TaskID    string
	Platform  string
	Status    model.TaskStatus
	Action    string
	ChannelID *int
	Q         string
}

type ArtifactTask struct {
	ID          int64
	TaskID      string
	Platform    string
	Status      model.TaskStatus
	Action      string
	ChannelID   int
	FailReason  string
	PrivateData string
	Data        string
	Properties  string
}

func ListTasks(ctx context.Context, filter TaskFilter, limit, offset int) ([]Task, int64, bool, error) {
	if model.DB == nil {
		return nil, 0, false, errors.New("main database is not initialized")
	}
	query := taskQuery(model.DB.WithContext(ctx), filter)
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, false, err
	}
	var rows []model.Task
	if err := taskQuery(model.DB.WithContext(ctx), filter).
		Select("id", "task_id", "platform", "user_id", "group", "channel_id", "action", "status", "fail_reason", "submit_time", "start_time", "finish_time", "updated_at", "progress", "private_data").
		Order("submit_time desc, id desc").Limit(limit + 1).Offset(offset).Find(&rows).Error; err != nil {
		return nil, 0, false, err
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	tasks := make([]Task, 0, len(rows))
	for i := range rows {
		tasks = append(tasks, projectTask(&rows[i]))
	}
	return tasks, total, hasMore, nil
}

func GetTask(ctx context.Context, taskID string) (Task, error) {
	if model.DB == nil {
		return Task{}, errors.New("main database is not initialized")
	}
	var row model.Task
	dataExpression := "CASE WHEN LENGTH(data) <= 65536 THEN data ELSE NULL END AS data"
	if common.UsingMainDatabase(common.DatabaseTypePostgreSQL) {
		dataExpression = "CASE WHEN LENGTH(CAST(data AS TEXT)) <= 65536 THEN data ELSE NULL END AS data"
	}
	if err := model.DB.WithContext(ctx).
		Select("id", "task_id", "platform", "user_id", "group", "channel_id", "action", "status", "fail_reason", "submit_time", "start_time", "finish_time", "updated_at", "progress", "private_data", dataExpression).
		Where("task_id = ?", taskID).Order("id desc").Limit(1).Take(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return Task{}, ErrNotFound
		}
		return Task{}, err
	}
	return projectTask(&row), nil
}

func GetTaskForArtifacts(ctx context.Context, taskID string) (ArtifactTask, error) {
	if model.DB == nil {
		return ArtifactTask{}, errors.New("main database is not initialized")
	}
	var row ArtifactTask
	if err := model.DB.WithContext(ctx).Table("tasks").
		Select("id", "task_id", "platform", "status", "action", "channel_id", "fail_reason", "private_data", "data", "properties").
		Where("task_id = ?", taskID).Order("id desc").Limit(1).Take(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ArtifactTask{}, ErrNotFound
		}
		return ArtifactTask{}, err
	}
	return row, nil
}

func taskQuery(db *gorm.DB, filter TaskFilter) *gorm.DB {
	query := db.Model(&model.Task{}).Where("submit_time >= ? AND submit_time <= ?", filter.Start, filter.End)
	if filter.TaskID != "" {
		query = query.Where("task_id = ?", filter.TaskID)
	}
	if filter.Platform != "" {
		query = query.Where("platform = ?", filter.Platform)
	}
	if filter.Status != "" {
		query = query.Where("status = ?", filter.Status)
	}
	if filter.Action != "" {
		query = query.Where("action = ?", filter.Action)
	}
	if filter.ChannelID != nil {
		query = query.Where("channel_id = ?", *filter.ChannelID)
	}
	if filter.Q != "" {
		pattern := "%" + escapeLike(filter.Q) + "%"
		query = query.Where("(task_id LIKE ? ESCAPE '!' OR fail_reason LIKE ? ESCAPE '!' OR action LIKE ? ESCAPE '!' OR platform LIKE ? ESCAPE '!')", pattern, pattern, pattern, pattern)
	}
	return query
}

func projectTask(row *model.Task) Task {
	requestID := ""
	if row.PrivateData.Execution != nil {
		requestID = row.PrivateData.Execution.RequestID
	}
	return Task{
		ID:             row.ID,
		TaskID:         row.TaskID,
		UpstreamTaskID: row.GetUpstreamTaskID(),
		Platform:       string(row.Platform),
		Status:         taskStatusName(row.Status),
		UpstreamStatus: safeUpstreamStatus(row.Data),
		Progress:       row.Progress,
		FailReason:     row.FailReason,
		ChannelID:      row.ChannelId,
		UserID:         row.UserId,
		Group:          row.Group,
		Action:         row.Action,
		SubmittedAt:    formatUnix(row.SubmitTime),
		StartedAt:      formatOptionalUnix(row.StartTime),
		CompletedAt:    formatOptionalUnix(row.FinishTime),
		UpdatedAt:      formatOptionalUnix(row.UpdatedAt),
		RequestID:      requestID,
	}
}

func safeUpstreamStatus(data json.RawMessage) string {
	if len(data) == 0 || len(data) > 64*1024 {
		return ""
	}
	var payload struct {
		Status         string          `json:"status"`
		UpstreamStatus string          `json:"upstream_status"`
		Data           json.RawMessage `json:"data"`
	}
	if err := common.Unmarshal(data, &payload); err != nil {
		return ""
	}
	status := payload.UpstreamStatus
	if status == "" {
		status = payload.Status
	}
	if status == "" && len(payload.Data) > 0 {
		var nested struct {
			Status string `json:"status"`
		}
		if err := common.Unmarshal(payload.Data, &nested); err == nil {
			status = nested.Status
		}
	}
	if len(status) == 0 || len(status) > 64 {
		return ""
	}
	for i := range len(status) {
		ch := status[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') {
			continue
		}
		switch ch {
		case '_', '-', '.', ':':
		default:
			return ""
		}
	}
	return status
}

func taskStatusName(value model.TaskStatus) string {
	switch value {
	case model.TaskStatusNotStart:
		return "not_start"
	case model.TaskStatusSubmitted:
		return "submitted"
	case model.TaskStatusQueued:
		return "queued"
	case model.TaskStatusInProgress:
		return "in_progress"
	case model.TaskStatusFailure:
		return "failure"
	case model.TaskStatusSuccess:
		return "success"
	default:
		return "unknown"
	}
}

func formatOptionalUnix(value int64) string {
	if value <= 0 {
		return ""
	}
	return formatUnix(value)
}

func NormalizeTaskStatus(value string) (model.TaskStatus, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "":
		return "", nil
	case "not_start":
		return model.TaskStatusNotStart, nil
	case "submitted":
		return model.TaskStatusSubmitted, nil
	case "queued":
		return model.TaskStatusQueued, nil
	case "in_progress":
		return model.TaskStatusInProgress, nil
	case "failure":
		return model.TaskStatusFailure, nil
	case "success":
		return model.TaskStatusSuccess, nil
	case "unknown":
		return model.TaskStatusUnknown, nil
	default:
		return "", errors.New("invalid task status")
	}
}
