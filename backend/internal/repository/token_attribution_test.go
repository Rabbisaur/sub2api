//go:build unit

package repository

import (
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestTokenAttributionPreparedRow(t *testing.T) {
	cols := strings.Split(usageLogSelectColumns, ", ")[1:]
	idx := -1
	for i, c := range cols {
		if c == "attribution" {
			idx = i
		}
	}
	require.NotEqual(t, -1, idx)
	require.Equal(t, "jsonb", usageLogInsertArgTypes[idx])
	p := prepareUsageLogInsert(&service.UsageLog{})
	require.JSONEq(t, `{"v":1,"state":"unavailable","reason":"missing_request_context"}`, p.args[idx].(string))
}
