package mcpagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/mcpagent/store"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay"
	relaychannel "github.com/QuantumNous/new-api/relay/channel"
	"github.com/QuantumNous/new-api/service"
)

type taskListData struct {
	Items []store.Task `json:"items"`
	Total int64        `json:"total"`
}

type taskArtifactsData struct {
	TaskID string            `json:"task_id"`
	Items  []taskArtifactDTO `json:"items"`
}

type taskArtifactDTO struct {
	Key        string `json:"key"`
	Type       string `json:"type"`
	MimeType   string `json:"mime_type,omitempty"`
	Size       *int64 `json:"size,omitempty"`
	Accessible bool   `json:"accessible"`
}

var artifactKeyPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._~-]{0,127}$`)

var artifactFallbackSlots = make(chan struct{}, 4)

type contextArtifactProvider interface {
	ListArtifactsContext(context.Context, *model.Task) ([]relaychannel.TaskArtifact, error)
}

type artifactProviderResult struct {
	artifacts []relaychannel.TaskArtifact
	err       error
}

func (a *Agent) listTasks(ctx context.Context, input ListTasksInput) Envelope {
	meta := a.newMeta(ctx, "tasks")
	timeRange, limit, offset, err := validateCommon(input.CommonParams, false, 100, time.Now())
	if err != nil {
		return a.invalidArgument(meta, err)
	}
	meta.TimeRange = &timeRange
	if input.TaskID != "" {
		if err := validateID(input.TaskID, "task_id", 191); err != nil {
			return a.invalidArgument(meta, err)
		}
	}
	if err := validateText(input.Platform, 64, "platform"); err != nil {
		return a.invalidArgument(meta, err)
	}
	if err := validateText(input.Action, 64, "action"); err != nil {
		return a.invalidArgument(meta, err)
	}
	if err := validatePositiveID(input.ChannelID, "channel_id"); err != nil {
		return a.invalidArgument(meta, err)
	}
	status, err := store.NormalizeTaskStatus(input.Status)
	if err != nil {
		return a.invalidArgument(meta, err)
	}
	start, end := unixRange(timeRange)
	items, total, hasMore, err := store.ListTasks(ctx, store.TaskFilter{
		Start: start, End: end, TaskID: input.TaskID, Platform: input.Platform, Status: status,
		Action: input.Action, ChannelID: input.ChannelID, Q: input.Q,
	}, limit, offset)
	if err != nil {
		return a.queryFailure(ctx, err, "tasks")
	}
	items = sanitizeTasks(items)
	envelope := Envelope{Status: StatusOK, Meta: meta}
	fitList(&a.cfg, &envelope, items, offset, hasMore, func(items []store.Task) any {
		return taskListData{Items: items, Total: total}
	})
	return envelope
}

func (a *Agent) getTask(ctx context.Context, input GetTaskInput) Envelope {
	meta := a.newMeta(ctx, "tasks")
	if err := validateID(input.TaskID, "task_id", 191); err != nil {
		return a.invalidArgument(meta, err)
	}
	item, err := store.GetTask(ctx, input.TaskID)
	if errors.Is(err, store.ErrNotFound) {
		return Envelope{Status: StatusNotFound, Meta: meta}
	}
	if err != nil {
		return a.queryFailure(ctx, err, "tasks")
	}
	meta.Count = 1
	item = sanitizeTask(item)
	end := item.CompletedAt
	if end == "" {
		end = item.UpdatedAt
	}
	if end == "" {
		end = item.SubmittedAt
	}
	meta.TimeRange = &TimeRange{Start: item.SubmittedAt, End: end}
	if item.UpstreamStatus == "" {
		meta.MissingFields = append(meta.MissingFields, "upstream_status")
	}
	return Envelope{Status: StatusOK, Data: item, Meta: meta}
}

func (a *Agent) getTaskArtifacts(ctx context.Context, input GetTaskArtifactsInput) Envelope {
	meta := a.newMeta(ctx, "tasks")
	if err := validateID(input.TaskID, "task_id", 191); err != nil {
		return a.invalidArgument(meta, err)
	}
	record, err := store.GetTaskForArtifacts(ctx, input.TaskID)
	if errors.Is(err, store.ErrNotFound) {
		return Envelope{Status: StatusNotFound, Meta: meta}
	}
	if err != nil {
		return a.queryFailure(ctx, err, "tasks")
	}
	task := artifactTaskModel(record)
	items, err := projectTaskArtifacts(ctx, task)
	if err != nil {
		return a.queryFailure(ctx, err, "tasks")
	}
	meta.Count = len(items)
	if len(items) > 0 {
		meta.MissingFields = append(meta.MissingFields, "artifact_size")
	}
	return Envelope{Status: StatusOK, Data: taskArtifactsData{TaskID: task.TaskID, Items: items}, Meta: meta}
}

func artifactTaskModel(record store.ArtifactTask) *model.Task {
	task := &model.Task{
		ID: record.ID, TaskID: record.TaskID, Platform: constant.TaskPlatform(record.Platform),
		Status: record.Status, Action: record.Action, ChannelId: record.ChannelID, FailReason: record.FailReason,
	}
	if record.PrivateData != "" {
		_ = common.UnmarshalJsonStr(record.PrivateData, &task.PrivateData)
	}
	if record.Properties != "" {
		_ = common.UnmarshalJsonStr(record.Properties, &task.Properties)
	}
	if record.Data != "" {
		task.Data = json.RawMessage(record.Data)
	}
	return task
}

func projectTaskArtifacts(ctx context.Context, task *model.Task) ([]taskArtifactDTO, error) {
	if task == nil || task.Status != model.TaskStatusSuccess || !task.ResultRetrievable() {
		return []taskArtifactDTO{}, nil
	}
	artifacts := make([]relaychannel.TaskArtifact, 0)
	if taskHasPluginExecution(task) {
		adaptor := relay.GetTaskAdaptor(task.Platform)
		if adaptor == nil {
			return nil, errors.New("任务产物插件不可用")
		}
		provider, ok := adaptor.(relaychannel.TaskArtifactProvider)
		if !ok {
			return []taskArtifactDTO{}, nil
		}
		var err error
		artifacts, err = listTaskArtifactsBounded(ctx, task, provider)
		if err != nil {
			return nil, fmt.Errorf("任务产物投影失败：%w", err)
		}
	} else if legacyVideoAvailable(task) {
		artifacts = append(artifacts, relaychannel.TaskArtifact{Key: "video", Type: "video", MimeType: "video/mp4"})
	}
	if len(artifacts) > 64 {
		return nil, errors.New("任务产物数量超过上限")
	}
	items := make([]taskArtifactDTO, 0, len(artifacts))
	seen := make(map[string]struct{}, len(artifacts))
	for _, artifact := range artifacts {
		if artifact.Key != strings.TrimSpace(artifact.Key) || artifact.Type != strings.TrimSpace(artifact.Type) ||
			!artifactKeyPattern.MatchString(artifact.Key) {
			return nil, errors.New("任务产物标识非法")
		}
		if _, exists := seen[artifact.Key]; exists {
			return nil, errors.New("任务产物标识重复")
		}
		seen[artifact.Key] = struct{}{}
		switch artifact.Type {
		case "video", "audio", "image", "file":
		default:
			return nil, errors.New("任务产物类型非法")
		}
		if len(artifact.MimeType) > 255 || strings.ContainsAny(artifact.MimeType, "\r\n") {
			return nil, errors.New("任务产物媒体类型非法")
		}
		_, accessErr := service.BuildTaskArtifactContentURL(task.TaskID, artifact.Key)
		items = append(items, taskArtifactDTO{
			Key: artifact.Key, Type: artifact.Type, MimeType: artifact.MimeType, Accessible: accessErr == nil,
		})
	}
	return items, nil
}

func listTaskArtifactsBounded(ctx context.Context, task *model.Task, provider relaychannel.TaskArtifactProvider) ([]relaychannel.TaskArtifact, error) {
	select {
	case artifactFallbackSlots <- struct{}{}:
	default:
		return nil, errors.New("任务产物插件繁忙")
	}
	done := make(chan artifactProviderResult, 1)
	go func() {
		defer func() { <-artifactFallbackSlots }()
		result := artifactProviderResult{}
		defer func() {
			if recovered := recover(); recovered != nil {
				result.err = errors.New("任务产物插件panic")
			}
			done <- result
		}()
		if contextProvider, ok := provider.(contextArtifactProvider); ok {
			result.artifacts, result.err = contextProvider.ListArtifactsContext(ctx, task)
		} else {
			result.artifacts, result.err = provider.ListArtifacts(task)
		}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case result := <-done:
		return result.artifacts, result.err
	}
}

func taskHasPluginExecution(task *model.Task) bool {
	return task != nil && task.PrivateData.Execution != nil && task.PrivateData.Execution.TaskPlugin != nil &&
		strings.TrimSpace(task.PrivateData.Execution.TaskPlugin.Key) != ""
}

func legacyVideoAvailable(task *model.Task) bool {
	if task == nil || task.Status != model.TaskStatusSuccess || taskHasPluginExecution(task) ||
		task.Platform == constant.TaskPlatformSuno || strings.TrimSpace(task.GetResultURL()) == "" {
		return false
	}
	switch constant.NormalizeTaskAction(task.Action) {
	case constant.TaskActionImageToVideo, constant.TaskActionTextToVideo, constant.TaskActionFirstTailToVideo,
		constant.TaskActionReferenceToVideo, constant.TaskActionRemix:
		return true
	default:
		return false
	}
}

func sanitizeTask(item store.Task) store.Task {
	if item.Status == "success" && strings.HasPrefix(strings.TrimSpace(item.FailReason), "http") {
		item.FailReason = ""
	}
	item.Platform = RedactText(item.Platform)
	item.Progress = RedactText(item.Progress)
	item.FailReason = RedactText(item.FailReason)
	item.Group = RedactText(item.Group)
	item.Action = RedactText(item.Action)
	return item
}

func sanitizeTasks(items []store.Task) []store.Task {
	for i := range items {
		items[i] = sanitizeTask(items[i])
	}
	return items
}
