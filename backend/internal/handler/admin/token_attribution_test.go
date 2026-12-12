package admin

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type attributionReaderStub struct {
	service.UsageLogRepository
	limit int
	after *service.AttributionPosition
}

func (s *attributionReaderStub) AttributionRows(_ context.Context, start, end time.Time, after *service.AttributionPosition, limit int) ([]service.AttributionRow, error) {
	s.limit = limit
	s.after = after
	if after != nil {
		return []service.AttributionRow{{UsageID: 2, CreatedAt: start}}, nil
	}
	return []service.AttributionRow{{UsageID: 1, CreatedAt: start}, {UsageID: 2, CreatedAt: start}}, nil
}
func (*attributionReaderStub) AttributionSummary(context.Context, time.Time, time.Time) (*service.AttributionSummary, error) {
	return &service.AttributionSummary{}, nil
}

func TestAttributionEndpoints(t *testing.T) {
	repo := &attributionReaderStub{}
	h := NewUsageHandler(service.NewUsageService(repo, nil, nil, nil), nil, nil, nil)
	r := gin.New()
	r.GET("/export", h.Attribution)
	r.GET("/summary", h.AttributionSummary)
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		return w
	}
	q := "?start=2026-03-01T00:00:00Z&end=2026-04-01T00:00:00Z"
	for _, path := range []string{"/export", "/export" + q + "&limit=0", "/export" + q + "&limit=1001", "/export" + q + "&cursor=bad", "/summary?start=2026-04-01T00:00:00Z&end=2026-03-01T00:00:00Z", "/summary?start=2026-01-01T00:00:00Z&end=2026-03-01T00:00:00Z"} {
		require.Equal(t, 400, get(path).Code, path)
	}
	require.Equal(t, 200, get("/summary"+q).Code)
	require.Equal(t, 200, get("/export"+q).Code)
	require.Equal(t, 501, repo.limit)
	var resp struct {
		Data struct {
			Items []service.AttributionRow `json:"items"`
			Next  string                   `json:"next_cursor"`
		} `json:"data"`
	}
	w := get("/export" + q + "&limit=1")
	require.Equal(t, 200, w.Code)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Data.Items, 1)
	require.NotEmpty(t, resp.Data.Next)
	w = get("/export" + q + "&limit=1&cursor=" + resp.Data.Next)
	require.Equal(t, 200, w.Code)
	require.Equal(t, int64(1), repo.after.ID)
	require.NotContains(t, w.Body.String(), "next_cursor")
}
