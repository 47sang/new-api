package mcpagent

import (
	"context"
	"errors"
	"time"

	"github.com/QuantumNous/new-api/mcpagent/store"
)

type channelListData struct {
	Items []store.Channel `json:"items"`
	Total int64           `json:"total"`
}

type channelDetailData struct {
	Channel         store.Channel      `json:"channel"`
	SensitiveConfig sensitiveConfig    `json:"sensitive_config"`
	RecentErrors    []store.RequestLog `json:"recent_errors"`
}

type sensitiveConfig struct {
	CredentialConfigured bool `json:"credential_configured"`
	BaseURLConfigured    bool `json:"base_url_configured"`
	HeadersConfigured    bool `json:"headers_configured"`
	ParamsConfigured     bool `json:"params_configured"`
}

func (a *Agent) listChannels(ctx context.Context, input ListChannelsInput) Envelope {
	meta := a.newMeta(ctx, "channels")
	if err := validateText(input.Q, 200, "q"); err != nil {
		return a.invalidArgument(meta, err)
	}
	if err := validatePositiveID(input.Type, "type"); err != nil {
		return a.invalidArgument(meta, err)
	}
	status, err := normalizeEnum(input.Status, "all", "all", "enabled", "disabled")
	if err != nil {
		return a.invalidArgument(meta, err)
	}
	if err := validateText(input.Group, 64, "group"); err != nil {
		return a.invalidArgument(meta, err)
	}
	if err := validateText(input.Model, 200, "model"); err != nil {
		return a.invalidArgument(meta, err)
	}
	limit, offset, err := validatePagination(input.Limit, input.Offset, 20, 100)
	if err != nil {
		return a.invalidArgument(meta, err)
	}
	items, total, hasMore, err := store.ListChannels(ctx, store.ChannelFilter{
		Q: input.Q, Type: input.Type, Status: status, Group: input.Group, Model: input.Model, Limit: limit, Offset: offset,
	})
	if err != nil {
		return a.queryFailure(ctx, err, "channels")
	}
	items = sanitizeChannels(items)
	envelope := Envelope{Status: StatusOK, Meta: meta}
	fitList(&a.cfg, &envelope, items, offset, hasMore, func(items []store.Channel) any {
		return channelListData{Items: items, Total: total}
	})
	return envelope
}

func (a *Agent) getChannel(ctx context.Context, input GetChannelInput) Envelope {
	meta := a.newMeta(ctx, "channels", "logs")
	if input.ChannelID <= 0 {
		return a.invalidArgument(meta, errors.New("channel_id 必须是正整数"))
	}
	item, err := store.GetChannel(ctx, input.ChannelID)
	if errors.Is(err, store.ErrNotFound) {
		return Envelope{Status: StatusNotFound, Meta: meta}
	}
	if err != nil {
		return a.queryFailure(ctx, err, "channels")
	}
	recentErrors, logErr := store.RecentChannelErrors(ctx, input.ChannelID, time.Now().Add(-24*time.Hour).Unix(), time.Now().Unix(), 20)
	if logErr != nil {
		meta.Warnings = append(meta.Warnings, "近期失败摘要不可用")
		meta.MissingLinks = append(meta.MissingLinks, "recent_errors")
	}
	recentErrors = sanitizeRequestLogs(recentErrors)
	meta.Count = 1
	now := time.Now()
	meta.TimeRange = &TimeRange{Start: formatTime(now.Add(-24 * time.Hour)), End: formatTime(now)}
	return Envelope{Status: StatusOK, Data: channelDetailData{
		Channel: sanitizeChannel(item),
		SensitiveConfig: sensitiveConfig{
			CredentialConfigured: item.CredentialConfigured,
			BaseURLConfigured:    item.BaseURLConfigured,
			HeadersConfigured:    item.HeadersConfigured,
			ParamsConfigured:     item.ParamsConfigured,
		},
		RecentErrors: recentErrors,
	}, Meta: meta}
}

func sanitizeChannel(item store.Channel) store.Channel {
	item.Name = RedactText(item.Name)
	item.Group = RedactText(item.Group)
	if item.TestTime > 0 {
		item.TestedAt = formatTime(time.Unix(item.TestTime, 0))
	}
	return item
}

func sanitizeChannels(items []store.Channel) []store.Channel {
	for i := range items {
		items[i] = sanitizeChannel(items[i])
	}
	return items
}
