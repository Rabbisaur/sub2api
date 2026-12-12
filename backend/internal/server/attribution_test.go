//go:build unit

package server_test

import (
	"reflect"
	"runtime"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/server"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAttributionCaptureRegisteredFirst(t *testing.T) {
	cfg := &config.Config{}
	settings := service.NewSettingService(newStubSettingRepo(), cfg)
	h := &handler.Handlers{MCPOAuth: handler.NewMCPOAuthHandler(nil, nil, nil, nil, cfg), Admin: &handler.AdminHandlers{}}
	next := func(c *gin.Context) { c.Next() }
	r := server.SetupRouter(gin.New(), h, next, next, next, next, next, next, nil, nil, nil, settings, nil, cfg, nil)
	for i, name := range []string{"CaptureAttribution", "Recovery", "RequestLogger"} {
		require.Contains(t, runtime.FuncForPC(reflect.ValueOf(r.Handlers[i]).Pointer()).Name(), name)
	}
}
