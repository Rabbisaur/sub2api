package repository

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

var _ service.AttributionReader = (*usageLogRepository)(nil)

// Keep SQL NULL distinct from an unsupported or malformed stored record.
const readableAttribution = `CASE
  WHEN attribution IS NULL THEN NULL
  WHEN attribution->'v' = '1'::jsonb AND attribution->>'state' IN
    ('unavailable','invalid','unlabelled','partial','complete')
    -- A field that cannot decode into the Go record must not count as a label.
    -- Missing fields give SQL NULL (allowed); explicit JSON null has type 'null'.
    AND COALESCE(jsonb_typeof(attribution->'machine'), 'string') = 'string'
    AND COALESCE(jsonb_typeof(attribution->'project'), 'string') = 'string'
    AND COALESCE(jsonb_typeof(attribution->'session'), 'string') = 'string'
    AND COALESCE(jsonb_typeof(attribution->'caller'), 'string') = 'string'
    AND COALESCE(jsonb_typeof(attribution->'claimed_machine'), 'string') = 'string'
    AND COALESCE(jsonb_typeof(attribution->'reason'), 'string') = 'string'
    AND (NOT attribution ? 'trust' OR (jsonb_typeof(attribution->'trust') = 'object'
      AND COALESCE(jsonb_typeof(attribution->'trust'->'machine'), 'string') = 'string'
      AND COALESCE(jsonb_typeof(attribution->'trust'->'project'), 'string') = 'string'
      AND COALESCE(jsonb_typeof(attribution->'trust'->'session'), 'string') = 'string'
      AND COALESCE(jsonb_typeof(attribution->'trust'->'caller'), 'string') = 'string'))
    -- JSONB considers 1.0 equal to 1; emit an integer for Go's decoder.
    THEN attribution || '{"v":1}'::jsonb
  ELSE '{"v":1,"state":"unavailable","reason":"unreadable_record"}'::jsonb
 END`

func (r *usageLogRepository) AttributionRows(ctx context.Context, start, end time.Time, after *service.AttributionPosition, limit int) ([]service.AttributionRow, error) {
	query := `
		SELECT id, api_key_id, request_id, created_at, model,
			COALESCE(requested_model, ''), COALESCE(upstream_model, ''),
			input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens,
			total_cost, actual_cost, billing_type, ` + readableAttribution + `
		FROM usage_logs WHERE created_at >= $1 AND created_at < $2`
	args := []any{start, end, limit}
	if after != nil {
		query += " AND (created_at,id) > ($4,$5)"
		args = append(args, after.CreatedAt, after.ID)
	}
	rows, err := r.sql.QueryContext(ctx, query+" ORDER BY created_at,id LIMIT $3", args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	items := make([]service.AttributionRow, 0)
	for rows.Next() {
		var x service.AttributionRow
		var raw []byte
		err := rows.Scan(
			&x.UsageID, &x.APIKeyID, &x.RequestID, &x.CreatedAt,
			&x.Model, &x.RequestedModel, &x.UpstreamModel,
			&x.InputTokens, &x.OutputTokens, &x.CacheCreationTokens, &x.CacheReadTokens,
			&x.TotalCost, &x.ActualCost, &x.BillingType, &raw,
		)
		if err != nil {
			return nil, err
		}
		if raw == nil {
			x.Attribution.State = "historic_gap"
		} else if err := json.Unmarshal(raw, &x.Attribution); err != nil {
			x.Attribution = *service.UnavailableAttribution("unreadable_record")
		}
		for _, v := range []*string{x.RequestID, &x.Model, &x.RequestedModel, &x.UpstreamModel} {
			if v != nil && config.AttributionSecret(*v, "") {
				*v = "[redacted]"
			}
		}
		items = append(items, x)
	}
	return items, rows.Err()
}

// GROUPING SETS also emits the total for an empty time range.
func (r *usageLogRepository) AttributionSummary(ctx context.Context, start, end time.Time) (*service.AttributionSummary, error) {
	const query = `WITH normalized AS MATERIALIZED (
  SELECT ` + readableAttribution + ` AS attribution,
    input_tokens,output_tokens,cache_creation_tokens,cache_read_tokens
  FROM usage_logs WHERE created_at >= $1 AND created_at < $2
 ), events AS (
  SELECT COALESCE(attribution->>'state','historic_gap') AS state, normalized.* FROM normalized
 ) SELECT GROUPING(state), COALESCE(state,''), count(*)::text,
  COALESCE(sum(input_tokens),0)::text, COALESCE(sum(output_tokens),0)::text,
  COALESCE(sum(cache_creation_tokens),0)::text, COALESCE(sum(cache_read_tokens),0)::text,
  count(*) FILTER (WHERE attribution IS NOT NULL AND NOT attribution ? 'machine')::text,
  count(*) FILTER (WHERE attribution IS NOT NULL AND NOT attribution ? 'project')::text,
  count(*) FILTER (WHERE attribution IS NOT NULL AND NOT attribution ? 'session')::text,
  count(*) FILTER (WHERE attribution IS NOT NULL AND NOT attribution ? 'caller')::text
 FROM events GROUP BY GROUPING SETS ((state),())`
	rows, err := r.sql.QueryContext(ctx, query, start, end)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	summary := &service.AttributionSummary{States: make(map[string]service.AttributionCounts)}
	for rows.Next() {
		var grouping int
		var state, machine, project, session, caller string
		var c service.AttributionCounts
		if err := rows.Scan(&grouping, &state, &c.Rows, &c.InputTokens, &c.OutputTokens, &c.CacheCreationTokens, &c.CacheReadTokens, &machine, &project, &session, &caller); err != nil {
			return nil, err
		}
		if grouping == 0 {
			summary.States[state] = c
			continue
		}
		summary.Total = c
		summary.Missing = map[string]string{"machine": machine, "project": project, "session": session, "caller": caller}
	}
	return summary, rows.Err()
}
