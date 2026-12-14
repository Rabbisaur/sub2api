package handler

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestAttributionTurnUsageWorker(t *testing.T) {
	record := service.ResolveAttribution([]string{"v=1;session=connection"}, config.AttributionBinding{}, "", "")
	conn := service.WithTokenAttribution(context.Background(), record)
	h := &OpenAIGatewayHandler{}
	for _, id := range []string{"resp_1", "resp_2"} {
		ctx, cancel := context.WithCancel(conn)
		var got *service.TokenAttribution
		h.submitOpenAIUsageRecordTask(ctx, &service.OpenAIForwardResult{RequestID: id}, func(worker context.Context) { got = service.TokenAttributionFromContext(worker) })
		cancel()
		require.Equal(t, record, got)
	}
}

type attributionUsageSink struct {
	service.UsageLogRepository
	rows chan *service.UsageLog
}

func (s *attributionUsageSink) Create(_ context.Context, row *service.UsageLog) (bool, error) {
	s.rows <- row
	return true, nil
}

func TestAttributionCyberForwardError(t *testing.T) {
	cfg := &config.Config{RunMode: config.RunModeSimple}
	logs := &attributionUsageSink{rows: make(chan *service.UsageLog, 1)}
	gw := service.NewOpenAIGatewayService(nil, logs, nil, nil, nil, nil, nil, cfg, nil, nil, service.NewBillingService(cfg, nil), nil, nil, nil, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
	h := &OpenAIGatewayHandler{gatewayService: gw}
	record := service.ResolveAttribution([]string{"v=1;project=p"}, config.AttributionBinding{}, "", "")
	c := newTestGinContext()
	parent := context.WithValue(context.Background(), ctxkey.ClientRequestID, "not-the-billing-id")
	c.Request = httptest.NewRequest("POST", "/v1/responses", nil).WithContext(service.WithTokenAttribution(parent, record))
	c.Header("X-Request-Id", "cyber-billing-id")
	service.MarkOpsCyberPolicy(c, service.CyberPolicyMark{UpstreamStatus: 400})
	key := &service.APIKey{ID: 1, User: &service.User{ID: 2}}
	h.recordCyberPolicyIfMarked(c, key, &service.Account{ID: 3}, nil, "gpt-5", true, nil, service.ChannelUsageFields{}, "")
	select {
	case row := <-logs.rows:
		require.Equal(t, "cyber-billing-id", row.RequestID)
		require.Equal(t, record, row.Attribution)
	case <-time.After(3 * time.Second):
		t.Fatal("no usage row")
	}
}
