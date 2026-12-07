package mcpagent

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/mcpagent/store"
	"github.com/QuantumNous/new-api/service/inflight"
)

type diagnosisData struct {
	Primary               primaryIdentifier      `json:"primary"`
	Request               *store.RequestLog      `json:"request,omitempty"`
	Task                  *store.Task            `json:"task,omitempty"`
	Session               *store.SessionSummary  `json:"session,omitempty"`
	RequestResponse       *store.RequestResponse `json:"request_response,omitempty"`
	RequestResponseStatus string                 `json:"request_response_status,omitempty"`
	SystemLogs            []systemLogLine        `json:"system_logs,omitempty"`
	SystemLogsStatus      string                 `json:"system_logs_status,omitempty"`
	ScannedFiles          int                    `json:"scanned_files"`
	Inflight              *inflightSummary       `json:"inflight,omitempty"`
	PollAfterSeconds      int                    `json:"poll_after_seconds,omitempty"`
	Timeline              []diagnosisEvent       `json:"timeline"`
}

type primaryIdentifier struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

type inflightSummary struct {
	RequestID             string `json:"request_id"`
	Model                 string `json:"model,omitempty"`
	ChannelID             int    `json:"channel_id"`
	ChannelName           string `json:"channel_name,omitempty"`
	Phase                 string `json:"phase"`
	StartedAt             string `json:"started_at"`
	EstimatedPromptTokens int    `json:"estimated_prompt_tokens"`
}

type diagnosisEvent struct {
	Timestamp string `json:"timestamp"`
	Type      string `json:"type"`
	Summary   string `json:"summary"`
	Source    string `json:"source"`
}

func (a *Agent) getRequestDiagnosis(ctx context.Context, input GetRequestDiagnosisInput) Envelope {
	meta := a.newMeta(ctx)
	now := time.Now()
	meta.TimeRange = &TimeRange{Start: formatTime(now.Add(-time.Hour)), End: formatTime(now)}
	primary, err := diagnosisPrimary(input)
	if err != nil {
		return a.invalidArgument(meta, err)
	}
	data := diagnosisData{Primary: primary, Timeline: []diagnosisEvent{}}
	var requestLog *store.RequestLog
	var task *store.Task
	var response *store.RequestResponse
	responseResolved := false

	switch primary.Type {
	case "log_id":
		item, _, err := store.GetRequestLog(ctx, input.LogID, "")
		if err == nil {
			sanitized := sanitizeRequestLog(item)
			requestLog = &sanitized
		} else if errors.Is(err, store.ErrLogIDUnsupported) {
			return errorEnvelope(StatusQueryFailed, "LOG_ID_UNSUPPORTED", "ClickHouse 日志库不支持按 log_id 查询", meta)
		} else if !errors.Is(err, store.ErrNotFound) {
			return a.queryFailure(ctx, err, "logs")
		}
	case "task_id":
		item, err := store.GetTask(ctx, input.TaskID)
		if err == nil {
			sanitized := sanitizeTask(item)
			task = &sanitized
			if item.RequestID != "" {
				logItem, _, logErr := store.GetRequestLog(ctx, nil, item.RequestID)
				if logErr == nil {
					sanitizedLog := sanitizeRequestLog(logItem)
					requestLog = &sanitizedLog
				} else if !errors.Is(logErr, store.ErrNotFound) {
					return a.queryFailure(ctx, logErr, "logs")
				}
			}
		} else if !errors.Is(err, store.ErrNotFound) {
			return a.queryFailure(ctx, err, "tasks")
		}
	case "upstream_request_id":
		item, err := store.GetLatestLogByUpstreamRequestID(ctx, input.UpstreamRequestID)
		if err == nil {
			sanitized := sanitizeRequestLog(item)
			requestLog = &sanitized
		} else if !errors.Is(err, store.ErrNotFound) {
			return a.queryFailure(ctx, err, "logs")
		}
	case "trace_id":
		item, err := store.GetLatestLogByTraceID(ctx, input.TraceID)
		if err == nil {
			sanitized := sanitizeRequestLog(item)
			requestLog = &sanitized
		} else if !errors.Is(err, store.ErrNotFound) {
			return a.queryFailure(ctx, err, "logs")
		} else {
			responseItem, responseErr := store.GetRequestResponseByTraceID(ctx, input.TraceID)
			switch {
			case responseErr == nil:
				response = &responseItem
				responseResolved = true
			case errors.Is(responseErr, store.ErrNotFound):
				data.RequestResponseStatus = StatusNotFound
			case errors.Is(responseErr, store.ErrRecordingDisabled):
				data.RequestResponseStatus = StatusRecordingDisabled
			default:
				return a.queryFailure(ctx, responseErr, "request_response")
			}
		}
	default:
		item, _, err := store.GetRequestLog(ctx, nil, primary.Value)
		if err == nil {
			sanitized := sanitizeRequestLog(item)
			requestLog = &sanitized
		} else if !errors.Is(err, store.ErrNotFound) {
			return a.queryFailure(ctx, err, "logs")
		}
	}

	requestID := ""
	if primary.Type == "request_id" {
		requestID = primary.Value
	}
	if requestLog != nil {
		requestID = requestLog.RequestID
		data.Request = requestLog
		meta.Sources = append(meta.Sources, "logs")
		if occurredAt, parseErr := parseISOTime(requestLog.OccurredAt); parseErr == nil {
			meta.TimeRange = &TimeRange{Start: formatTime(occurredAt.Add(-5 * time.Minute)), End: formatTime(occurredAt.Add(5 * time.Minute))}
		}
		if requestLog.TaskID != "" && task == nil {
			item, err := store.GetTask(ctx, requestLog.TaskID)
			if err == nil {
				sanitized := sanitizeTask(item)
				task = &sanitized
			} else if !errors.Is(err, store.ErrNotFound) {
				return a.queryFailure(ctx, err, "tasks")
			}
		}
	}
	if task != nil {
		data.Task = task
		meta.Sources = append(meta.Sources, "tasks")
		if requestID == "" || primary.Type == "task_id" {
			requestID = task.RequestID
		}
	}

	responseStatus := ""
	sessionID := ""
	if requestLog != nil {
		sessionID = requestLog.SessionID
	}
	if response != nil {
		requestID = response.RequestID
		responseStatus = StatusOK
		sessionID = response.SessionID
		if input.IncludeRequestResponse {
			data.RequestResponse = response
		}
		data.RequestResponseStatus = StatusOK
		meta.Sources = appendUnique(meta.Sources, "request_response")
		responseResolved = true
	}
	if requestID != "" && !responseResolved {
		item, err := store.GetRequestResponse(ctx, requestID, false, 0)
		switch {
		case err == nil:
			response = &item
			responseStatus = StatusOK
			if sessionID == "" {
				sessionID = item.SessionID
			}
			meta.Sources = appendUnique(meta.Sources, "request_response")
		case errors.Is(err, store.ErrRecordingDisabled):
			responseStatus = StatusRecordingDisabled
		case errors.Is(err, store.ErrNotFound):
			responseStatus = StatusNotFound
		default:
			return a.queryFailure(ctx, err, "request_response")
		}
		data.RequestResponseStatus = responseStatus
		if responseStatus == StatusNotFound || responseStatus == StatusRecordingDisabled {
			meta.MissingLinks = append(meta.MissingLinks, "request_response")
		}
		if input.IncludeRequestResponse && response != nil {
			data.RequestResponse = response
		}
	}

	if requestLog == nil && task == nil && response == nil {
		if requestID != "" {
			if record, ok := findInflight(requestID); ok {
				data.Inflight = &record
				data.PollAfterSeconds = 2
				meta.Sources = appendUnique(meta.Sources, "inflight")
				meta.MissingLinks = append(meta.MissingLinks, "request_log")
				meta.Count = 1
				return Envelope{Status: StatusPending, Data: data, Meta: meta}
			}
		}
		meta.MissingLinks = append(meta.MissingLinks, "request_log")
		return Envelope{Status: StatusNotFound, Data: data, Meta: meta}
	}

	if requestLog != nil {
		if requestLog.UpstreamRequestID == "" {
			meta.MissingLinks = append(meta.MissingLinks, "upstream_request_id")
		}
		if requestLog.TaskID != "" && task == nil {
			meta.MissingLinks = append(meta.MissingLinks, "task")
		}
	} else {
		meta.MissingLinks = append(meta.MissingLinks, "request_log")
	}
	if sessionID != "" {
		summary, err := store.GetSessionSummary(ctx, sessionID)
		if err == nil {
			data.Session = &summary
			meta.Sources = appendUnique(meta.Sources, "request_response")
		} else if !errors.Is(err, store.ErrRecordingDisabled) {
			return a.queryFailure(ctx, err, "request_response")
		} else {
			meta.MissingLinks = append(meta.MissingLinks, "session")
		}
	} else {
		meta.MissingLinks = append(meta.MissingLinks, "session")
	}
	finalStatus := StatusOK
	if requestLog != nil && requestLog.RedactionTruncated {
		finalStatus = StatusTruncated
		meta.Truncated = true
	}
	if input.IncludeSystemLogs && requestID != "" {
		logStart, logEnd := time.Now().Add(-time.Hour), time.Now()
		if requestLog != nil {
			if occurredAt, parseErr := parseISOTime(requestLog.OccurredAt); parseErr == nil {
				logStart, logEnd = occurredAt.Add(-5*time.Minute), occurredAt.Add(5*time.Minute)
			}
		}
		lines, scannedFiles, _, truncated, warnings, err := readSystemLogs(ctx, *common.LogDir, systemLogParams{
			Start: logStart, End: logEnd, Limit: min(200, a.cfg.SystemLogMaxLines),
			Level: "all", RequestID: requestID, Before: 0, After: 0,
			MaxFiles: a.cfg.SystemLogMaxFiles, MaxBytes: min(a.cfg.SystemLogMaxBytes, envelopeBudget(&a.cfg)),
			MaxFileBytes: int64(a.cfg.SystemLogMaxFileBytes),
		})
		data.ScannedFiles = scannedFiles
		for _, line := range lines {
			if line.Truncated {
				truncated = true
				break
			}
		}
		if err != nil || scannedFiles == 0 {
			data.SystemLogsStatus = StatusLogsUnavailable
			meta.Warnings = append(meta.Warnings, "相关系统日志不可用")
			meta.MissingLinks = append(meta.MissingLinks, "system_logs")
			finalStatus = StatusLogsUnavailable
		} else {
			data.SystemLogs = lines
			data.SystemLogsStatus = StatusOK
			if truncated {
				data.SystemLogsStatus = StatusTruncated
				meta.Truncated = true
				finalStatus = StatusTruncated
			}
			meta.Sources = append(meta.Sources, "system_logs")
			meta.Warnings = append(meta.Warnings, warnings...)
		}
	}
	data.Timeline = buildDiagnosisTimeline(data)
	meta.Count = len(data.Timeline)
	if wireEnvelopeSize(&Envelope{Status: finalStatus, Data: data, Meta: meta}) > a.cfg.MaxResponseBytes {
		data.SystemLogs = nil
		data.Timeline = buildDiagnosisTimeline(data)
		meta.Truncated = true
		meta.MissingLinks = append(meta.MissingLinks, "system_logs")
		return Envelope{Status: StatusTruncated, Data: data, Meta: meta}
	}
	return Envelope{Status: finalStatus, Data: data, Meta: meta}
}

func diagnosisPrimary(input GetRequestDiagnosisInput) (primaryIdentifier, error) {
	count := 0
	primary := primaryIdentifier{}
	if input.LogID != nil {
		count++
		primary = primaryIdentifier{Type: "log_id", Value: strconv.Itoa(*input.LogID)}
	}
	for _, item := range []struct {
		typ   string
		value string
	}{
		{"trace_id", input.TraceID}, {"request_id", input.RequestID}, {"upstream_request_id", input.UpstreamRequestID}, {"task_id", input.TaskID},
	} {
		if item.value == "" {
			continue
		}
		count++
		primary = primaryIdentifier{Type: item.typ, Value: item.value}
	}
	if count != 1 {
		return primaryIdentifier{}, errors.New("trace_id、request_id、upstream_request_id、task_id、log_id 必须且只能提供一个")
	}
	switch primary.Type {
	case "log_id":
		if input.LogID == nil || *input.LogID <= 0 {
			return primaryIdentifier{}, errors.New("log_id 必须是正整数")
		}
	case "request_id":
		if err := validateRequestID(primary.Value, primary.Type); err != nil {
			return primaryIdentifier{}, err
		}
	case "trace_id":
		if err := validateID(primary.Value, primary.Type, 40); err != nil {
			return primaryIdentifier{}, err
		}
		if len(primary.Value) < 8 || !validRequestID(primary.Value) {
			return primaryIdentifier{}, errors.New("trace_id 格式非法")
		}
	case "upstream_request_id":
		if err := validateID(primary.Value, primary.Type, 128); err != nil {
			return primaryIdentifier{}, err
		}
	case "task_id":
		if err := validateID(primary.Value, primary.Type, 191); err != nil {
			return primaryIdentifier{}, err
		}
	}
	return primary, nil
}

func appendUnique(values []string, value string) []string {
	if slices.Contains(values, value) {
		return values
	}
	return append(values, value)
}

func findInflight(requestID string) (inflightSummary, bool) {
	for _, record := range inflight.TakeSnapshot().Inflight {
		if record.Id != requestID {
			continue
		}
		return inflightSummary{
			RequestID: record.Id, Model: RedactText(record.Model), ChannelID: record.ChannelId,
			ChannelName: RedactText(record.ChannelName), Phase: string(record.Phase),
			StartedAt: formatTime(time.Unix(record.StartTime, 0)), EstimatedPromptTokens: record.EstimatedPromptTokens,
		}, true
	}
	return inflightSummary{}, false
}

func buildDiagnosisTimeline(data diagnosisData) []diagnosisEvent {
	events := make([]diagnosisEvent, 0)
	if data.Request != nil {
		events = append(events, diagnosisEvent{Timestamp: data.Request.OccurredAt, Type: "request", Summary: RedactText(data.Request.Model), Source: "logs"})
	}
	if data.Task != nil {
		events = append(events, diagnosisEvent{Timestamp: data.Task.SubmittedAt, Type: "task_submitted", Summary: data.Task.TaskID, Source: "tasks"})
		if data.Task.StartedAt != "" {
			events = append(events, diagnosisEvent{Timestamp: data.Task.StartedAt, Type: "task_started", Summary: data.Task.TaskID, Source: "tasks"})
		}
		if data.Task.CompletedAt != "" {
			events = append(events, diagnosisEvent{Timestamp: data.Task.CompletedAt, Type: "task_completed", Summary: data.Task.Status, Source: "tasks"})
		}
	}
	for _, line := range data.SystemLogs {
		if line.Timestamp == "" {
			continue
		}
		events = append(events, diagnosisEvent{Timestamp: line.Timestamp, Type: "system_log", Summary: RedactText(line.Message), Source: line.Source})
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].Timestamp < events[j].Timestamp })
	return events
}
