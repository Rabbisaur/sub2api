package admin

import (
	"encoding/base64"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type attributionPage struct {
	Items []service.AttributionRow `json:"items"`
	Next  string                   `json:"next_cursor,omitempty"`
}

type attributionQuery struct {
	start, end time.Time
	limit      int
	after      *service.AttributionPosition
}

func parseAttributionQuery(raw string, paged bool) (attributionQuery, bool) {
	q := attributionQuery{limit: 500}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return q, false
	}
	for k, v := range values {
		if len(v) != 1 || v[0] == "" {
			return q, false
		}
		switch k {
		case "start", "end":
		case "limit", "cursor":
			if !paged {
				return q, false
			}
		default:
			return q, false
		}
	}
	q.start, err = time.Parse(time.RFC3339, values.Get("start"))
	if err != nil {
		return q, false
	}
	q.end, err = time.Parse(time.RFC3339, values.Get("end"))
	if err != nil || !q.end.After(q.start) || q.end.Sub(q.start) > 31*24*time.Hour {
		return q, false
	}
	if v := values.Get("limit"); v != "" {
		q.limit, err = strconv.Atoi(v)
		if err != nil || q.limit < 1 || q.limit > 1000 {
			return q, false
		}
	}
	if v := values.Get("cursor"); v != "" {
		if len(v) > 128 {
			return q, false
		}
		b, err := base64.RawURLEncoding.DecodeString(v)
		if err != nil {
			return q, false
		}
		stamp, key, ok := strings.Cut(string(b), "|")
		if !ok {
			return q, false
		}
		at, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil || at.Before(q.start) || !at.Before(q.end) {
			return q, false
		}
		id, err := strconv.ParseInt(key, 10, 64)
		if err != nil || id < 1 {
			return q, false
		}
		q.after = &service.AttributionPosition{CreatedAt: at, ID: id}
	}
	return q, true
}

func (h *UsageHandler) Attribution(c *gin.Context) {
	q, ok := parseAttributionQuery(c.Request.URL.RawQuery, true)
	if !ok {
		response.BadRequest(c, "Invalid attribution range or pagination")
		return
	}
	reader, err := h.usageService.AttributionReader()
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	rows, err := reader.AttributionRows(c.Request.Context(), q.start, q.end, q.after, q.limit+1)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	page := attributionPage{Items: rows}
	if len(rows) > q.limit {
		page.Items = rows[:q.limit]
		last := rows[q.limit-1]
		key := last.CreatedAt.UTC().Format(time.RFC3339Nano) + "|" + strconv.FormatInt(last.UsageID, 10)
		page.Next = base64.RawURLEncoding.EncodeToString([]byte(key))
	}
	response.Success(c, page)
}

func (h *UsageHandler) AttributionSummary(c *gin.Context) {
	q, ok := parseAttributionQuery(c.Request.URL.RawQuery, false)
	if !ok {
		response.BadRequest(c, "Invalid attribution range")
		return
	}
	reader, err := h.usageService.AttributionReader()
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	summary, err := reader.AttributionSummary(c.Request.Context(), q.start, q.end)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, summary)
}
