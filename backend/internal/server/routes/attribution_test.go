package routes

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	m "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type attributionRouteRepo struct{ *keyBillingRouteAPIKeyRepo }

func (*attributionRouteRepo) UpdateLastUsed(context.Context, int64, time.Time) error { return nil }

func TestAttributionGatewayRoutes(t *testing.T) {
	for _, mode := range []string{config.RunModeStandard, config.RunModeSimple} {
		t.Run(mode, func(t *testing.T) {
			testAttributionGatewayRoutes(t, mode)
		})
	}
}

func testAttributionGatewayRoutes(t *testing.T, mode string) {
	cfg := &config.Config{RunMode: mode}
	cfg.Gateway.AttributionKeyBindings = "4=station"
	u := &service.User{ID: 1, Balance: 10, Status: service.StatusActive}
	key := &service.APIKey{ID: 4, UserID: 1, User: u, Status: service.StatusActive, Key: "local-key"}
	keys := service.NewAPIKeyService(&attributionRouteRepo{&keyBillingRouteAPIKeyRepo{apiKey: key}}, nil, nil, nil, nil, nil, cfg)
	r := gin.New()
	r.Use(m.CaptureAttribution())
	var record *service.TokenAttribution
	r.Use(func(c *gin.Context) {
		for k := range c.Request.Header {
			require.False(t, strings.EqualFold(k, "X-Sub2api-Attribution"))
		}
		c.Next()
		record = service.TokenAttributionFromContext(c.Request.Context())
	})
	RegisterGatewayRoutes(r, &handler.Handlers{Gateway: &handler.GatewayHandler{}, OpenAIGateway: &handler.OpenAIGatewayHandler{}}, m.NewAPIKeyAuthMiddleware(keys, nil, cfg), keys, nil, nil, service.NewSettingService(&mcpRouteSettingsRepo{}, cfg), nil, cfg)
	paths := []string{"/v1/messages", "/v1beta/models/m:generateContent", "/responses", "/backend-api/codex/responses", "/antigravity/v1/messages", "/antigravity/v1beta/models/m:generateContent", "/antigravity/models"}
	if mode == config.RunModeSimple {
		paths = []string{"/v1/messages", "/v1beta/models/m:generateContent"}
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			method := "POST"
			if path == "/antigravity/models" {
				method = "GET"
			}
			for _, authed := range []bool{false, true} {
				req := httptest.NewRequest(method, path, strings.NewReader("{}"))
				req.Header["x-SUB2api-Attribution"] = []string{"v=1;project=p"}
				if authed {
					req.Header.Set("x-api-key", key.Key)
				}
				r.ServeHTTP(httptest.NewRecorder(), req)
				if authed {
					require.NotNil(t, record, path)
					require.Equal(t, "p", record.Project)
					require.Equal(t, "station", record.Machine)
				} else {
					require.Nil(t, record)
				}
			}
		})
	}
}
