package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	ws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAttributionWebSocketTwoTurns(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := ws.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = conn.CloseNow() }()
		for i := 1; i <= 2; i++ {
			if _, _, err := conn.Read(ctx); err != nil {
				t.Error(err)
				return
			}
			event := fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_turn_%d","model":"gpt-5.4","usage":{"input_tokens":2,"output_tokens":1}}}`, i)
			if err := conn.Write(ctx, ws.MessageText, []byte(event)); err != nil {
				t.Error(err)
				return
			}
		}
		_, _, _ = conn.Read(ctx)
	}))
	defer upstream.Close()
	logs := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 2)}
	h := attributionWSHandler(t, upstream.URL, logs)
	group := int64(1)
	key := &service.APIKey{ID: 1, GroupID: &group, User: &service.User{ID: 1, Status: service.StatusActive}}
	r := gin.New()
	r.Use(middleware.CaptureAttribution(), middleware.ClientRequestID(), func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), key)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1, Concurrency: 1})
	}, middleware.ResolveAttribution(""))
	r.GET("/responses", h.ResponsesWebSocket)
	server := httptest.NewServer(r)
	defer server.Close()
	headers := http.Header{"X-Sub2api-Attribution": []string{"v=1;session=connection"}}
	conn, _, err := ws.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/responses", &ws.DialOptions{HTTPHeader: headers})
	require.NoError(t, err)
	defer func() { _ = conn.CloseNow() }()
	for i := 1; i <= 2; i++ {
		require.NoError(t, conn.Write(ctx, ws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.4"}`)))
		_, event, err := conn.Read(ctx)
		require.NoError(t, err)
		id := fmt.Sprintf("resp_turn_%d", i)
		require.Contains(t, string(event), id)
		select {
		case row := <-logs.created:
			require.Equal(t, id, row.RequestID)
			require.NotNil(t, row.Attribution)
			require.Equal(t, "connection", row.Attribution.Session)
			require.Equal(t, "asserted", row.Attribution.Trust.Session)
		case <-ctx.Done():
			t.Fatal("missing WebSocket usage row")
		}
	}
}

func attributionWSHandler(t *testing.T, url string, logs service.UsageLogRepository) *OpenAIGatewayHandler {
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	account := service.Account{ID: 1, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"api_key": "test", "base_url": url}, Extra: map[string]any{"openai_apikey_responses_websockets_v2_enabled": true, "openai_apikey_responses_websockets_v2_mode": service.OpenAIWSIngressModePassthrough}}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	gw := service.NewOpenAIGatewayService(&openAIWSUsageHandlerAccountRepoStub{account: account}, logs, nil, nil, nil, nil, nil, cfg, nil, nil, service.NewBillingService(cfg, nil), nil, billing, nil, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
	slot := func(context.Context, int64, int, string) (bool, error) { return true, nil }
	cache := &concurrencyCacheMock{acquireUserSlotFn: slot, acquireAccountSlotFn: slot}
	return &OpenAIGatewayHandler{cfg: cfg, gatewayService: gw, billingCacheService: billing, apiKeyService: &service.APIKeyService{}, concurrencyHelper: NewConcurrencyHelper(service.NewConcurrencyService(cache), SSEPingFormatNone, time.Second)}
}
