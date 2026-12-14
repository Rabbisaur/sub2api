//go:build integration

package repository

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTokenAttributionMigration(t *testing.T) {
	tx := testTx(t)
	_, err := tx.Exec(`CREATE TEMP TABLE usage_logs(id int) ON COMMIT DROP; INSERT INTO usage_logs VALUES (1)`)
	require.NoError(t, err)
	migration, err := migrations.FS.ReadFile("253_usage_log_token_attribution.sql")
	require.NoError(t, err)
	_, err = tx.Exec(string(migration))
	require.NoError(t, err)
	var historic bool
	require.NoError(t, tx.QueryRow(`SELECT attribution IS NULL FROM usage_logs WHERE id=1`).Scan(&historic))
	require.True(t, historic)
	var record string
	require.NoError(t, tx.QueryRow(`INSERT INTO usage_logs(id) VALUES(2) RETURNING attribution`).Scan(&record))
	require.JSONEq(t, `{"v":1,"state":"unavailable","reason":"writer_unspecified"}`, record)
}

func TestTokenAttributionPersistenceAndExport(t *testing.T) {
	ctx := context.Background()
	client := testEntClient(t)
	marker := uuid.NewString()
	user := mustCreateUser(t, client, &service.User{Email: "email-" + marker + "@example.org"})
	key := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, Key: "key-" + marker, Name: "name-" + marker})
	account := mustCreateAccount(t, client, &service.Account{Name: "account-" + marker})
	tx := testTx(t)
	repo := newUsageLogRepositoryWithSQL(client, tx)
	at := time.Date(2001, 3, 4, 0, 0, 0, 0, time.UTC)
	ua, ip, up := "agent-"+marker, "192.0.2.77", "up-"+marker
	partial := service.ResolveAttribution([]string{"v=1;project=p"}, config.AttributionBinding{}, "", "")
	upstreamModel := "prefix/Sk-upstream"
	for i := 0; i < 4; i++ {
		row := &service.UsageLog{UserID: user.ID, APIKeyID: key.ID, AccountID: account.ID, RequestID: "ghp_" + uuid.NewString(), Model: "a/Sk-fake", UpstreamModel: &upstreamModel, CreatedAt: at, Attribution: partial, InputTokens: i + 1, OutputTokens: 2, CacheCreationTokens: 3, CacheReadTokens: 4, UserAgent: &ua, IPAddress: &ip, UpstreamRequestID: &up}
		p := prepareUsageLogInsert(row)
		switch i {
		case 0:
			_, err := repo.createSingle(ctx, tx, row)
			require.NoError(t, err)
		case 1:
			require.NoError(t, execUsageLogInsertNoResult(ctx, tx, p))
		case 2:
			query, args := buildUsageLogBatchInsertQuery([]string{"one"}, map[string]usageLogInsertPrepared{"one": p})
			_, err := tx.Exec(query, args...)
			require.NoError(t, err)
		case 3:
			query, args := buildUsageLogBestEffortInsertQuery([]usageLogInsertPrepared{p})
			_, err := tx.Exec(query, args...)
			require.NoError(t, err)
		}
		var raw string
		require.NoError(t, tx.QueryRow(`SELECT attribution FROM usage_logs WHERE request_id=$1`, row.RequestID).Scan(&raw))
		want, err := json.Marshal(partial)
		require.NoError(t, err)
		require.JSONEq(t, string(want), raw)
		var id int64
		require.NoError(t, tx.QueryRow(`SELECT id FROM usage_logs WHERE request_id=$1`, row.RequestID).Scan(&id))
		stored, err := repo.GetByID(ctx, id)
		require.NoError(t, err)
		require.Equal(t, partial, stored.Attribution)
		if i == 0 {
			_, err := tx.Exec(`UPDATE usage_logs SET attribution=NULL WHERE id=$1`, row.ID)
			require.NoError(t, err)
		}
	}
	end := at.Add(time.Second)
	var ids []int64
	var after *service.AttributionPosition
	for page := 0; page < 2; page++ {
		items, err := repo.AttributionRows(ctx, at, end, after, 2)
		require.NoError(t, err)
		require.Len(t, items, 2)
		for _, item := range items {
			ids = append(ids, item.UsageID)
			require.NotNil(t, item.RequestID)
			assert.Equal(t, "[redacted]", *item.RequestID)
			assert.Equal(t, "[redacted]", item.UpstreamModel)
			require.Equal(t, "[redacted]", item.Model)
			require.Equal(t, "[redacted]", item.RequestedModel)
			raw, err := json.Marshal(item)
			require.NoError(t, err)
			require.NotContains(t, string(raw), marker)
			require.NotContains(t, string(raw), ip)
			if len(ids) == 1 {
				require.Equal(t, "historic_gap", item.Attribution.State)
			} else {
				require.Equal(t, *partial, item.Attribution)
			}
		}
		after = &service.AttributionPosition{CreatedAt: at, ID: ids[len(ids)-1]}
	}
	require.Len(t, ids, 4)
	for i := 1; i < len(ids); i++ {
		require.Greater(t, ids[i], ids[i-1])
	}
	summary, err := repo.AttributionSummary(ctx, at, end)
	require.NoError(t, err)
	require.Equal(t, service.AttributionCounts{Rows: "4", InputTokens: "10", OutputTokens: "8", CacheCreationTokens: "12", CacheReadTokens: "16"}, summary.Total)
	require.Equal(t, service.AttributionCounts{Rows: "3", InputTokens: "9", OutputTokens: "6", CacheCreationTokens: "9", CacheReadTokens: "12"}, summary.States["partial"])
	require.Equal(t, service.AttributionCounts{Rows: "1", InputTokens: "1", OutputTokens: "2", CacheCreationTokens: "3", CacheReadTokens: "4"}, summary.States["historic_gap"])
	require.Equal(t, map[string]string{"machine": "3", "project": "0", "session": "3", "caller": "3"}, summary.Missing)
}

func TestTokenAttributionSummaryStates(t *testing.T) {
	tx := testTx(t)
	// Isolate the aggregate from both the export query and the event writer.
	_, err := tx.Exec(`CREATE TEMP TABLE usage_logs AS SELECT created_at, input_tokens,
 output_tokens,cache_creation_tokens,cache_read_tokens,attribution FROM public.usage_logs WITH NO DATA`)
	require.NoError(t, err)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := at.Add(time.Hour)
	records := []any{nil, `{"v":1,"state":"unavailable"}`, `{"v":1,"state":"invalid","machine":"bound"}`, `{"v":1,"state":"unlabelled"}`, `{"v":1,"state":"partial","caller":"cli"}`, `{"v":1,"state":"complete","machine":"m","project":"p","session":"s","caller":"c"}`}
	for i, rec := range records {
		_, err := tx.Exec(`INSERT INTO usage_logs VALUES ($1,$2,2,3,4,$3)`, at, i+1, rec)
		require.NoError(t, err)
	}
	_, err = tx.Exec(`INSERT INTO usage_logs VALUES ($1,99,99,99,99,NULL)`, end)
	require.NoError(t, err)
	repo := newUsageLogRepositoryWithSQL(nil, tx)
	summary, err := repo.AttributionSummary(context.Background(), at, end)
	require.NoError(t, err)
	states := map[string]string{"historic_gap": "1", "unavailable": "2", "invalid": "3", "unlabelled": "4", "partial": "5", "complete": "6"}
	require.Len(t, summary.States, len(states))
	for state, input := range states {
		require.Equal(t, service.AttributionCounts{Rows: "1", InputTokens: input, OutputTokens: "2", CacheCreationTokens: "3", CacheReadTokens: "4"}, summary.States[state], state)
	}
	require.Equal(t, service.AttributionCounts{Rows: "6", InputTokens: "21", OutputTokens: "12", CacheCreationTokens: "18", CacheReadTokens: "24"}, summary.Total)
	require.Equal(t, map[string]string{"machine": "3", "project": "4", "session": "4", "caller": "3"}, summary.Missing)
}

func TestTokenAttributionUnreadableRecords(t *testing.T) {
	ctx := context.Background()
	client := testEntClient(t)
	user := mustCreateUser(t, client, &service.User{Email: uuid.NewString() + "@example.org"})
	key := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, Key: uuid.NewString(), Name: "test"})
	account := mustCreateAccount(t, client, &service.Account{Name: uuid.NewString()})
	tx := testTx(t)
	repo := newUsageLogRepositoryWithSQL(client, tx)
	at := time.Date(2002, 3, 4, 0, 0, 0, 0, time.UTC)
	normal := service.ResolveAttribution([]string{"v=1;machine=m"}, config.AttributionBinding{}, "", "")
	unreadable := service.UnavailableAttribution("unreadable_record")
	cases := []struct {
		name string
		raw  string
	}{
		{"string version", `{"v":"1","state":"complete"}`},
		{"missing state", `{"v":1}`},
		{"empty state", `{"v":1,"state":""}`},
		{"unsupported version", `{"v":2,"state":"complete","machine":"x"}`},
		{"scalar record", `"text"`},
		{"machine", `{"v":1,"state":"partial","machine":123}`},
		{"project", `{"v":1,"state":"partial","project":123}`},
		{"session", `{"v":1,"state":"partial","session":123}`},
		{"caller", `{"v":1,"state":"partial","caller":123}`},
		{"claimed_machine", `{"v":1,"state":"partial","claimed_machine":123}`},
		{"reason", `{"v":1,"state":"partial","reason":123}`},
		{"trust.machine", `{"v":1,"state":"partial","trust":{"machine":[]}}`},
		{"trust.project", `{"v":1,"state":"partial","trust":{"project":[]}}`},
		{"trust.session", `{"v":1,"state":"partial","trust":{"session":[]}}`},
		{"null label", `{"v":1,"state":"partial","machine":null}`},
		{"non-object trust", `{"v":1,"state":"partial","trust":[]}`},
		{"trust.caller", `{"v":1,"state":"partial","trust":{"caller":[]}}`},
	}
	insert := func(t *testing.T, at time.Time, raw any) {
		t.Helper()
		row := &service.UsageLog{UserID: user.ID, APIKeyID: key.ID, AccountID: account.ID, RequestID: uuid.NewString(), Model: "m", CreatedAt: at}
		_, err := repo.createSingle(ctx, tx, row)
		require.NoError(t, err)
		_, err = tx.Exec(`UPDATE usage_logs SET attribution=$1 WHERE id=$2`, raw, row.ID)
		require.NoError(t, err)
	}
	// Use a separate time window per record so the summary identifies the
	// failing case. The summary exposes state counts, not reasons.
	for i, tc := range cases {
		start := at.Add(time.Duration(i) * time.Second)
		end := start.Add(time.Second)
		t.Run(tc.name, func(t *testing.T) {
			insert(t, start, tc.raw)
			t.Run("export", func(t *testing.T) {
				rows, err := repo.AttributionRows(ctx, start, end, nil, 2)
				require.NoError(t, err)
				require.Len(t, rows, 1)
				require.Equal(t, *unreadable, rows[0].Attribution)
			})
			t.Run("summary", func(t *testing.T) {
				s, err := repo.AttributionSummary(ctx, start, end)
				require.NoError(t, err)
				require.Equal(t, "1", s.Total.Rows)
				require.Equal(t, map[string]service.AttributionCounts{"unavailable": s.Total}, s.States)
				require.Equal(t, map[string]string{"machine": "1", "project": "1", "session": "1", "caller": "1"}, s.Missing)
			})
		})
	}
	controlsAt := at.Add(time.Duration(len(cases)) * time.Second)
	end := controlsAt.Add(time.Second)
	insert(t, controlsAt, nil)
	_, err := repo.createSingle(ctx, tx, &service.UsageLog{UserID: user.ID, APIKeyID: key.ID, AccountID: account.ID, RequestID: uuid.NewString(), Model: "m", CreatedAt: controlsAt, Attribution: normal})
	require.NoError(t, err)
	t.Run("usage list", func(t *testing.T) {
		logs, _, err := repo.ListByUserAndTimeRange(ctx, user.ID, at, end)
		require.NoError(t, err)
		require.Len(t, logs, len(cases)+2)
		require.Equal(t, normal, logs[0].Attribution)
		require.Nil(t, logs[1].Attribution)
		// The usage list checks Go decode errors, not the SQL readability rule.
		require.Equal(t, unreadable, logs[2].Attribution, "trust.caller")
		require.Equal(t, unreadable, logs[len(logs)-1].Attribution, "string version")
	})
	t.Run("export", func(t *testing.T) {
		rows, err := repo.AttributionRows(ctx, controlsAt, end, nil, 3)
		require.NoError(t, err)
		require.Len(t, rows, 2)
		require.Equal(t, service.TokenAttribution{State: "historic_gap"}, rows[0].Attribution)
		require.Equal(t, *normal, rows[1].Attribution)
	})
	t.Run("summary", func(t *testing.T) {
		s, err := repo.AttributionSummary(ctx, at, end)
		require.NoError(t, err)
		require.Len(t, s.States, 3)
		require.Equal(t, "17", s.States["unavailable"].Rows)
		require.Equal(t, "1", s.States["historic_gap"].Rows)
		require.Equal(t, "1", s.States["partial"].Rows)
		require.Equal(t, "19", s.Total.Rows)
		require.Equal(t, map[string]string{"machine": "17", "project": "18", "session": "18", "caller": "18"}, s.Missing)
	})
}
