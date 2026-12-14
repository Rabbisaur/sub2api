package middleware

import (
	"fmt"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

const attributionCaptureKey = "gateway.attribution.capture"

type capturedAttribution struct{ values []string }

// Avoid exposing raw claims through diagnostics that format the Gin context.
func (capturedAttribution) Format(w fmt.State, _ rune) { _, _ = w.Write([]byte("[private]")) }

func CaptureAttribution() gin.HandlerFunc {
	return func(c *gin.Context) {
		var values []string
		for k, v := range c.Request.Header {
			if strings.EqualFold(k, "X-Sub2api-Attribution") {
				values = append(values, v...)
				delete(c.Request.Header, k)
			}
		}
		if len(values) > 0 {
			c.Set(attributionCaptureKey, capturedAttribution{values})
		}
		c.Next()
	}
}

func ResolveAttribution(rawBindings string) gin.HandlerFunc {
	bindings, err := config.ParseAttributionBindings(rawBindings)
	if err != nil {
		// Startup validation should already have reported invalid bindings.
		panic(err)
	}
	return func(c *gin.Context) {
		k, ok := GetAPIKeyFromContext(c)
		if ok && k != nil {
			raw, _ := c.Get(attributionCaptureKey)
			capture, _ := raw.(capturedAttribution)
			record := service.ResolveAttribution(capture.values, bindings[k.ID], k.Key, service.ExtractClientSessionID(c))
			c.Set(attributionCaptureKey, nil)
			c.Request = c.Request.WithContext(service.WithTokenAttribution(c.Request.Context(), record))
		}
		c.Next()
	}
}
