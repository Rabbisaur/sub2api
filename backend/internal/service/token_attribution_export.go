package service

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// AttributionRow is the complete admin export allowlist. Do not embed UsageLog.
type AttributionRow struct {
	UsageID             int64            `json:"usage_id"`
	APIKeyID            int64            `json:"api_key_id"`
	RequestID           *string          `json:"request_id"`
	CreatedAt           time.Time        `json:"created_at"`
	Model               string           `json:"model"`
	RequestedModel      string           `json:"requested_model"`
	UpstreamModel       string           `json:"upstream_model"`
	InputTokens         int64            `json:"input_tokens"`
	OutputTokens        int64            `json:"output_tokens"`
	CacheCreationTokens int64            `json:"cache_creation_tokens"`
	CacheReadTokens     int64            `json:"cache_read_tokens"`
	TotalCost           json.Number      `json:"total_cost"`
	ActualCost          json.Number      `json:"actual_cost"`
	BillingType         int8             `json:"billing_type"`
	Attribution         TokenAttribution `json:"attribution"`
}

type AttributionPosition struct {
	CreatedAt time.Time
	ID        int64
}

type AttributionCounts struct {
	Rows                string `json:"rows"`
	InputTokens         string `json:"input_tokens"`
	OutputTokens        string `json:"output_tokens"`
	CacheCreationTokens string `json:"cache_creation_tokens"`
	CacheReadTokens     string `json:"cache_read_tokens"`
}

type AttributionSummary struct {
	Total   AttributionCounts            `json:"total"`
	States  map[string]AttributionCounts `json:"states"`
	Missing map[string]string            `json:"missing"`
}

type AttributionReader interface {
	AttributionRows(context.Context, time.Time, time.Time, *AttributionPosition, int) ([]AttributionRow, error)
	AttributionSummary(context.Context, time.Time, time.Time) (*AttributionSummary, error)
}

// The attribution reader does not need any of the user-facing usage queries.
func (s *UsageService) AttributionReader() (AttributionReader, error) {
	reader, ok := s.usageRepo.(AttributionReader)
	if !ok {
		return nil, errors.New("attribution reader unavailable")
	}
	return reader, nil
}
