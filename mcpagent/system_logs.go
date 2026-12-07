package mcpagent

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
)

type systemLogLine struct {
	Timestamp string `json:"timestamp,omitempty"`
	Level     string `json:"level"`
	Message   string `json:"message"`
	Source    string `json:"source"`
	Line      int    `json:"line"`
	Truncated bool   `json:"-"`
}

type systemLogsData struct {
	Items        []systemLogLine `json:"items"`
	ScannedFiles int             `json:"scanned_files"`
	ScannedBytes int64           `json:"scanned_bytes"`
}

type systemLogCursor struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Done bool   `json:"done"`
}

type systemLogParams struct {
	Start             time.Time
	End               time.Time
	Limit             int
	Level             string
	Q                 string
	RequestID         string
	UpstreamRequestID string
	TaskID            string
	Module            string
	Before            int
	After             int
	CursorFile        string
	CursorLine        int
	CursorDone        bool
	MaxFiles          int
	MaxBytes          int
	MaxFileBytes      int64
}

type systemLogProgress struct {
	eof           bool
	added         bool
	lastAddedLine int
}

type systemLogCandidate struct {
	Path     string
	Name     string
	ModTime  time.Time
	FileTime time.Time
}

type pendingLogLine struct {
	line systemLogLine
	size int
}

var (
	logLineTimePattern  = regexp.MustCompile(`^\[[^\]]+\]\s+(\d{4}/\d{2}/\d{2} - \d{2}:\d{2}:\d{2})`)
	logLevelPattern     = regexp.MustCompile(`^\[([^\]]+)\]`)
	fileNameTimePattern = regexp.MustCompile(`(\d{14})`)
)

func (a *Agent) searchSystemLogs(ctx context.Context, input SearchSystemLogsInput) Envelope {
	meta := a.newMeta(ctx, "system_logs")
	maxLimit := min(2000, a.cfg.SystemLogMaxLines)
	timeRange, limit, offset, err := validateCommon(input.CommonParams, true, maxLimit, time.Now())
	if err != nil {
		return a.invalidArgument(meta, err)
	}
	meta.TimeRange = &timeRange
	level, err := normalizeEnum(input.Level, "all", "all", "debug", "info", "warn", "error", "fatal")
	if err != nil {
		return a.invalidArgument(meta, err)
	}
	if input.RequestID != "" {
		if err := validateRequestID(input.RequestID, "request_id"); err != nil {
			return a.invalidArgument(meta, err)
		}
	}
	if input.UpstreamRequestID != "" {
		if err := validateID(input.UpstreamRequestID, "upstream_request_id", 128); err != nil {
			return a.invalidArgument(meta, err)
		}
	}
	if input.TaskID != "" {
		if err := validateID(input.TaskID, "task_id", 191); err != nil {
			return a.invalidArgument(meta, err)
		}
	}
	if err := validateText(input.Module, 64, "module"); err != nil {
		return a.invalidArgument(meta, err)
	}
	before, after, err := contextLines(input.Before, input.After)
	if err != nil {
		return a.invalidArgument(meta, err)
	}
	start, _ := parseISOTime(timeRange.Start)
	end, _ := parseISOTime(timeRange.End)
	if input.Cursor != "" {
		if _, err := decodeSystemLogCursor(input.Cursor); err != nil {
			return a.invalidArgument(meta, err)
		}
		offset = 0
	}
	if offset > cfgMaxInt-limit {
		return a.invalidArgument(meta, errors.New("offset 超出安全范围"))
	}
	params := systemLogParams{
		Start: start, End: end, Limit: limit + offset, Level: level, Q: input.Q,
		RequestID: input.RequestID, UpstreamRequestID: input.UpstreamRequestID, TaskID: input.TaskID,
		Module: input.Module, Before: before, After: after,
		MaxFiles: a.cfg.SystemLogMaxFiles, MaxBytes: min(a.cfg.SystemLogMaxBytes, envelopeBudget(&a.cfg)),
		MaxFileBytes: int64(a.cfg.SystemLogMaxFileBytes),
	}
	items, scannedFiles, scannedBytes, truncated, warnings, nextCursor, err := readSystemLogsWithCursor(ctx, *common.LogDir, params, input.Cursor)
	if len(warnings) > 0 {
		meta.Warnings = append(meta.Warnings, warnings...)
	}
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return a.queryFailure(ctx, err, "system_logs")
		}
		return Envelope{Status: StatusLogsUnavailable, Meta: meta}
	}
	if scannedFiles == 0 {
		return Envelope{Status: StatusLogsUnavailable, Meta: meta}
	}
	for _, line := range items {
		if line.Truncated {
			truncated = true
			break
		}
	}
	if offset >= len(items) {
		items = []systemLogLine{}
	} else if offset > 0 {
		items = items[offset:]
	}
	meta.Count = len(items)
	meta.HasMore = truncated
	if truncated {
		next := offset + len(items)
		if next == offset {
			next++
		}
		meta.NextOffset = &next
	}
	meta.Truncated = truncated
	if truncated && nextCursor != "" {
		meta.Cursor = nextCursor
	}
	status := StatusOK
	if truncated {
		status = StatusTruncated
	}
	return Envelope{Status: status, Data: systemLogsData{Items: items, ScannedFiles: scannedFiles, ScannedBytes: scannedBytes}, Meta: meta}
}

func contextLines(beforeValue, afterValue *int) (int, int, error) {
	before, after := 0, 0
	if beforeValue != nil {
		before = *beforeValue
	}
	if afterValue != nil {
		after = *afterValue
	}
	if before < 0 || before > 20 || after < 0 || after > 20 {
		return 0, 0, errors.New("before 与 after 必须在 0 到 20 之间")
	}
	return before, after, nil
}

func readSystemLogs(ctx context.Context, root string, params systemLogParams) ([]systemLogLine, int, int64, bool, []string, error) {
	items, files, bytes, truncated, warnings, _, err := readSystemLogsWithCursor(ctx, root, params, "")
	return items, files, bytes, truncated, warnings, err
}

func readSystemLogsWithCursor(ctx context.Context, root string, params systemLogParams, cursorValue string) ([]systemLogLine, int, int64, bool, []string, string, error) {
	cursor := systemLogCursor{}
	if cursorValue != "" {
		decoded, err := decodeSystemLogCursor(cursorValue)
		if err != nil {
			return nil, 0, 0, false, nil, "", err
		}
		cursor = decoded
		params.CursorFile = cursor.File
		params.CursorLine = cursor.Line
		params.CursorDone = cursor.Done
	}
	if strings.TrimSpace(root) == "" {
		return nil, 0, 0, false, nil, "", errors.New("日志目录未配置")
	}
	absoluteRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, 0, 0, false, nil, "", err
	}
	resolvedRoot, err := filepath.EvalSymlinks(absoluteRoot)
	if err != nil {
		return nil, 0, 0, false, nil, "", err
	}
	entries, err := os.ReadDir(resolvedRoot)
	if err != nil {
		return nil, 0, 0, false, nil, "", err
	}
	candidates := make([]systemLogCandidate, 0)
	warnings := make([]string, 0)
	discoveryTruncated := false
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, 0, 0, false, nil, "", err
		}
		if entry.Type()&os.ModeSymlink != 0 || !strings.HasSuffix(entry.Name(), ".log") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("日志文件 %s 状态读取失败", entry.Name()))
			discoveryTruncated = true
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		path := filepath.Join(resolvedRoot, entry.Name())
		realPath, err := filepath.EvalSymlinks(path)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("日志文件 %s 真实路径解析失败", entry.Name()))
			discoveryTruncated = true
			continue
		}
		if !pathWithin(resolvedRoot, realPath) {
			warnings = append(warnings, fmt.Sprintf("日志文件 %s 真实路径越界", entry.Name()))
			discoveryTruncated = true
			continue
		}
		fileTime := parseFileNameTime(entry.Name())
		if fileTime.IsZero() {
			fileTime = info.ModTime()
		}
		if info.ModTime().Before(params.Start) || fileTime.After(params.End) {
			continue
		}
		candidates = append(candidates, systemLogCandidate{Path: realPath, Name: entry.Name(), ModTime: info.ModTime(), FileTime: fileTime})
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].Name > candidates[j].Name })
	if cursor.File != "" {
		filtered := make([]systemLogCandidate, 0, len(candidates))
		for _, candidate := range candidates {
			if candidate.Name > cursor.File {
				continue
			}
			if candidate.Name == cursor.File && cursor.Done {
				continue
			}
			filtered = append(filtered, candidate)
		}
		candidates = filtered
	}
	truncated := discoveryTruncated
	if len(candidates) > params.MaxFiles {
		candidates = candidates[:params.MaxFiles]
		truncated = true
	}
	items := make([]systemLogLine, 0)
	selected := make(map[string]struct{})
	scannedFiles := 0
	var scannedBytes int64
	var outputBytes int64
	nextCursor := cursor
	for _, candidate := range candidates {
		progress := systemLogProgress{}
		fileTruncated, fileWarnings, err := readSystemLogFile(ctx, candidate, params, selected, &items, &scannedBytes, &outputBytes, &progress)
		scannedFiles++
		truncated = truncated || fileTruncated
		warnings = append(warnings, fileWarnings...)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return items, scannedFiles, scannedBytes, true, warnings, encodeSystemLogCursor(nextCursor), err
			}
			warnings = append(warnings, fmt.Sprintf("日志文件 %s 读取失败", candidate.Name))
			truncated = true
			continue
		}
		if progress.added {
			nextCursor = systemLogCursor{File: candidate.Name, Line: progress.lastAddedLine, Done: progress.eof}
		} else if progress.eof {
			nextCursor = systemLogCursor{File: candidate.Name, Done: true}
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Source != items[j].Source {
			return items[i].Source > items[j].Source
		}
		return items[i].Line < items[j].Line
	})
	if len(items) == 0 && len(warnings) > 0 {
		return items, scannedFiles, scannedBytes, truncated, warnings, encodeSystemLogCursor(nextCursor), errors.New("系统日志不可读")
	}
	return items, scannedFiles, scannedBytes, truncated, warnings, encodeSystemLogCursor(nextCursor), nil
}

func readSystemLogFile(ctx context.Context, candidate systemLogCandidate, params systemLogParams, selected map[string]struct{}, items *[]systemLogLine, scannedBytes, outputBytes *int64, progress *systemLogProgress) (bool, []string, error) {
	lstat, err := os.Lstat(candidate.Path)
	if err != nil {
		return false, nil, err
	}
	if !lstat.Mode().IsRegular() {
		return false, nil, errors.New("不是常规文件")
	}
	file, err := os.Open(candidate.Path)
	if err != nil {
		return false, nil, err
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil {
		return false, nil, err
	}
	if !os.SameFile(lstat, stat) {
		return false, nil, errors.New("文件在读取前发生变化")
	}
	truncated := false
	warnings := make([]string, 0)
	if stat.Size() > params.MaxFileBytes {
		if _, err := file.Seek(stat.Size()-params.MaxFileBytes, io.SeekStart); err != nil {
			return false, nil, err
		}
		truncated = true
		warnings = append(warnings, fmt.Sprintf("日志文件 %s 超过单文件扫描上限", candidate.Name))
	}
	reader := bufio.NewReaderSize(io.LimitReader(file, params.MaxFileBytes), 64*1024)
	if stat.Size() > params.MaxFileBytes {
		if _, _, err := readBoundedLine(ctx, reader, 64*1024); err != nil && !errors.Is(err, io.EOF) {
			return truncated, warnings, err
		}
	}
	ring := make([]pendingLogLine, 0, params.Before)
	afterRemaining := 0
	lineNumber := 0
	for {
		if err := ctx.Err(); err != nil {
			return truncated, warnings, err
		}
		text, lineTruncated, readErr := readBoundedLine(ctx, reader, 64*1024)
		if text != "" || (readErr == nil) {
			lineNumber++
			*scannedBytes += int64(len(text))
			if lineTruncated {
				truncated = true
				text += "…[已截断]"
			}
			lineTime, hasTime := parseLogLineTime(text)
			if params.CursorFile == candidate.Name && !params.CursorDone && lineNumber <= params.CursorLine {
				// 已由上一页返回的行不重复处理。
			} else if strings.Contains(text, "[MCP_AGENT_AUDIT]") {
				// 审计行只用于安全审计，不作为业务日志匹配或上下文返回。
			} else if hasTime && (lineTime.Before(params.Start) || lineTime.After(params.End)) {
				ring = ring[:0]
				afterRemaining = 0
			} else {
				line := systemLogLine{Timestamp: formatOptionalTime(lineTime, hasTime), Level: logLineLevel(text), Message: text, Source: candidate.Name, Line: lineNumber}
				pending := pendingLogLine{line: line, size: len(text) + len(candidate.Name) + 64}
				if systemLogMatches(text, line.Level, params) {
					if addSystemLogLine(selected, items, pending, params, outputBytes, progress) {
						return true, warnings, nil
					}
					for _, previous := range ring {
						if addSystemLogLine(selected, items, previous, params, outputBytes, progress) {
							return true, warnings, nil
						}
					}
					afterRemaining = params.After
				} else if afterRemaining > 0 {
					if addSystemLogLine(selected, items, pending, params, outputBytes, progress) {
						return true, warnings, nil
					}
					afterRemaining--
				}
				if params.Before > 0 {
					if len(ring) == params.Before {
						ring = ring[1:]
					}
					ring = append(ring, pending)
				}
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return truncated, warnings, readErr
		}
	}
	progress.eof = true
	return truncated, warnings, nil
}

func addSystemLogLine(selected map[string]struct{}, items *[]systemLogLine, pending pendingLogLine, params systemLogParams, outputBytes *int64, progress *systemLogProgress) bool {
	key := fmt.Sprintf("%s:%d", pending.line.Source, pending.line.Line)
	if _, exists := selected[key]; exists {
		return false
	}
	if len(*items) >= params.Limit || *outputBytes+int64(pending.size) > int64(params.MaxBytes) {
		return true
	}
	selected[key] = struct{}{}
	progress.added = true
	progress.lastAddedLine = max(progress.lastAddedLine, pending.line.Line)
	pending.line.Message, pending.line.Truncated = redactTextWithStatus(pending.line.Message)
	*items = append(*items, pending.line)
	*outputBytes += int64(pending.size)
	return false
}

func readBoundedLine(ctx context.Context, reader *bufio.Reader, maxBytes int) (string, bool, error) {
	var builder strings.Builder
	truncated := false
	for {
		if err := ctx.Err(); err != nil {
			return builder.String(), truncated, err
		}
		fragment, err := reader.ReadSlice('\n')
		remaining := maxBytes - builder.Len()
		if len(fragment) > remaining {
			if remaining > 0 {
				builder.Write(fragment[:remaining])
			}
			truncated = true
		} else {
			builder.Write(fragment)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			return strings.TrimSuffix(builder.String(), "\n"), truncated, err
		}
		return strings.TrimSuffix(builder.String(), "\n"), truncated, nil
	}
}

func systemLogMatches(text, level string, params systemLogParams) bool {
	if strings.Contains(text, "[MCP_AGENT_AUDIT]") {
		return false
	}
	if params.Level != "all" && params.Level != level {
		return false
	}
	for _, filter := range []string{params.Q, params.RequestID, params.UpstreamRequestID, params.TaskID, params.Module} {
		if filter != "" && !strings.Contains(text, filter) {
			return false
		}
	}
	return true
}

func logLineLevel(text string) string {
	match := logLevelPattern.FindStringSubmatch(text)
	if len(match) != 2 {
		return "info"
	}
	switch strings.ToUpper(match[1]) {
	case "DEBUG", "GIN-DEBUG":
		return "debug"
	case "INFO", "SYS", "GIN":
		return "info"
	case "WARN", "WARNING":
		return "warn"
	case "ERR", "ERROR":
		return "error"
	case "FATAL":
		return "fatal"
	default:
		return "info"
	}
}

func parseLogLineTime(text string) (time.Time, bool) {
	match := logLineTimePattern.FindStringSubmatch(text)
	if len(match) != 2 {
		return time.Time{}, false
	}
	parsed, err := time.ParseInLocation("2006/01/02 - 15:04:05", match[1], time.Local)
	return parsed, err == nil
}

func parseFileNameTime(name string) time.Time {
	match := fileNameTimePattern.FindStringSubmatch(name)
	if len(match) != 2 {
		return time.Time{}
	}
	parsed, err := time.ParseInLocation("20060102150405", match[1], time.Local)
	if err != nil {
		return time.Time{}
	}
	return parsed
}

func formatOptionalTime(value time.Time, present bool) string {
	if !present {
		return ""
	}
	return formatTime(value)
}

func encodeSystemLogCursor(cursor systemLogCursor) string {
	if cursor.File == "" {
		return ""
	}
	encoded, _ := common.Marshal(cursor)
	return base64.RawURLEncoding.EncodeToString(encoded)
}

func decodeSystemLogCursor(value string) (systemLogCursor, error) {
	if len(value) > 512 {
		return systemLogCursor{}, errors.New("系统日志游标非法")
	}
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return systemLogCursor{}, err
	}
	var cursor systemLogCursor
	if err := common.Unmarshal(raw, &cursor); err != nil || cursor.File == "" || filepath.Base(cursor.File) != cursor.File || cursor.Line < 0 {
		return systemLogCursor{}, errors.New("系统日志游标非法")
	}
	return cursor, nil
}

func pathWithin(root, path string) bool {
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}
