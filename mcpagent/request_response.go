package mcpagent

import (
	"context"
	"errors"

	"github.com/QuantumNous/new-api/mcpagent/store"
)

func (a *Agent) getRequestResponse(ctx context.Context, input GetRequestResponseInput) Envelope {
	meta := a.newMeta(ctx, "request_response")
	if err := validateRequestID(input.RequestID, "request_id"); err != nil {
		return a.invalidArgument(meta, err)
	}
	if input.IncludeBody && !a.cfg.AllowRawBody {
		return errorEnvelope(StatusForbidden, "RAW_BODY_DISABLED", "服务端未允许查询原始正文", meta)
	}
	maxBodyBytes := min(maxRawBodyBytes, max(256, a.cfg.MaxResponseBytes))
	item, err := store.GetRequestResponse(ctx, input.RequestID, input.IncludeBody, maxBodyBytes)
	if errors.Is(err, store.ErrRecordingDisabled) {
		return Envelope{Status: StatusRecordingDisabled, Meta: meta}
	}
	if errors.Is(err, store.ErrNotFound) {
		return Envelope{Status: StatusNotFound, Meta: meta}
	}
	if err != nil {
		return a.queryFailure(ctx, err, "request_response")
	}
	if input.IncludeBody {
		var requestTruncated, responseTruncated bool
		item.RequestBody, requestTruncated = RedactBodyWithStatus(item.RequestBody)
		item.ResponseBody, responseTruncated = RedactBodyWithStatus(item.ResponseBody)
		item.Truncated = item.Truncated || requestTruncated || responseTruncated
	}
	meta.Count = 1
	status := StatusOK
	if item.Truncated {
		status = StatusTruncated
		meta.Truncated = true
	}
	envelope := Envelope{Status: status, Data: item, Meta: meta}
	for wireEnvelopeSize(&envelope) > a.cfg.MaxResponseBytes && (item.RequestBody != "" || item.ResponseBody != "") {
		if len(item.RequestBody) >= len(item.ResponseBody) {
			item.RequestBody = halveUTF8Bytes(item.RequestBody)
		} else {
			item.ResponseBody = halveUTF8Bytes(item.ResponseBody)
		}
		item.Truncated = true
		envelope.Data = item
		envelope.Status = StatusTruncated
		envelope.Meta.Truncated = true
	}
	return envelope
}
