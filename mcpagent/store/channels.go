package store

import (
	"context"
	"errors"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"gorm.io/gorm"
)

type Channel struct {
	ID             int    `json:"channel_id"`
	Name           string `json:"name"`
	Type           int    `json:"type"`
	Status         string `json:"status"`
	Group          string `json:"group,omitempty"`
	Models         string `json:"models"`
	Priority       *int64 `json:"priority,omitempty"`
	Weight         *uint  `json:"weight,omitempty"`
	ResponseTimeMS int    `json:"response_time_ms"`
	TestedAt       string `json:"tested_at,omitempty"`
	TestTime       int64  `json:"-"`

	CredentialConfigured bool `json:"-"`
	BaseURLConfigured    bool `json:"-"`
	HeadersConfigured    bool `json:"-"`
	ParamsConfigured     bool `json:"-"`
}

type ChannelFilter struct {
	Q      string
	Type   *int
	Status string
	Group  string
	Model  string
	Limit  int
	Offset int
}

func ListChannels(ctx context.Context, filter ChannelFilter) ([]Channel, int64, bool, error) {
	if model.DB == nil {
		return nil, 0, false, errors.New("main database is not initialized")
	}
	query := channelQuery(model.DB.WithContext(ctx), filter)
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, false, err
	}
	var rows []Channel
	if err := channelQuery(model.DB.WithContext(ctx), filter).
		Select(channelSelectColumns()).
		Order("id desc").Limit(filter.Limit + 1).Offset(filter.Offset).Scan(&rows).Error; err != nil {
		return nil, 0, false, err
	}
	hasMore := len(rows) > filter.Limit
	if hasMore {
		rows = rows[:filter.Limit]
	}
	if rows == nil {
		rows = []Channel{}
	}
	return rows, total, hasMore, nil
}

func GetChannel(ctx context.Context, channelID int) (Channel, error) {
	if model.DB == nil {
		return Channel{}, errors.New("main database is not initialized")
	}
	var row Channel
	if err := model.DB.WithContext(ctx).Table("channels").
		Select(channelSelectColumns()).Where("id = ?", channelID).Take(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return Channel{}, ErrNotFound
		}
		return Channel{}, err
	}
	return row, nil
}

func RecentChannelErrors(ctx context.Context, channelID int, start, end int64, limit int) ([]RequestLog, error) {
	if model.LOG_DB == nil {
		return nil, errors.New("log database is not initialized")
	}
	var rows []model.Log
	if err := model.LOG_DB.WithContext(ctx).
		Select("id", "user_id", "created_at", "type", "content", "token_name", "model_name", "quota", "prompt_tokens", "completion_tokens", "use_time", "channel_id", "group", "request_id", "upstream_request_id", "other").
		Where("channel_id = ? AND type = ? AND created_at >= ? AND created_at <= ?", channelID, model.LogTypeError, start, end).
		Order(logOrder()).Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	logs := make([]RequestLog, 0, len(rows))
	for i := range rows {
		logs = append(logs, projectLog(&rows[i]))
	}
	return logs, nil
}

func channelQuery(db *gorm.DB, filter ChannelFilter) *gorm.DB {
	query := db.Model(&model.Channel{})
	if filter.Q != "" {
		query = query.Where("name LIKE ? ESCAPE '!'", "%"+escapeLike(filter.Q)+"%")
	}
	if filter.Type != nil {
		query = query.Where("type = ?", *filter.Type)
	}
	if filter.Status == "enabled" {
		query = query.Where("status = ?", common.ChannelStatusEnabled)
	} else if filter.Status == "disabled" {
		query = query.Where("status IN ?", []int{common.ChannelStatusManuallyDisabled, common.ChannelStatusAutoDisabled})
	}
	query = model.ApplyChannelGroupFilter(query, filter.Group)
	if filter.Model != "" {
		query = query.Where("models LIKE ? ESCAPE '!'", "%"+escapeLike(filter.Model)+"%")
	}
	return query
}

func channelSelectColumns() string {
	keyColumn := "`key`"
	groupColumn := "`group`"
	if common.UsingMainDatabase(common.DatabaseTypePostgreSQL) {
		keyColumn = `"key"`
		groupColumn = `"group"`
	}
	return "id, name, type, CASE WHEN status = 1 THEN 'enabled' WHEN status IN (2, 3) THEN 'disabled' ELSE 'unknown' END AS status, " + groupColumn + ", models, priority, weight, response_time, test_time, " +
		"CASE WHEN " + keyColumn + " <> '' THEN 1 ELSE 0 END AS credential_configured, " +
		"CASE WHEN base_url IS NOT NULL AND base_url <> '' THEN 1 ELSE 0 END AS base_url_configured, " +
		"CASE WHEN header_override IS NOT NULL AND header_override <> '' THEN 1 ELSE 0 END AS headers_configured, " +
		"CASE WHEN param_override IS NOT NULL AND param_override <> '' THEN 1 ELSE 0 END AS params_configured"
}
