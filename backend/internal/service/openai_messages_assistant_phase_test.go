package service

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const openAIMessagesPhaseFixture = `{"model":"claude-sonnet-4-5","max_tokens":16,"messages":[{"role":"user","content":"go"},{"role":"assistant","content":[{"type":"text","text":"let me look"},{"type":"tool_use","id":"call_A","name":"Read","input":{"file_path":"/a"}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_A","content":"ok"}]},{"role":"assistant","content":[{"type":"text","text":"all done"}]},{"role":"user","content":"next"}],"stream":false}`

func TestPhase_ServiceSelectedAccountOnly(t *testing.T) {
	tests := []struct {
		name        string
		platform    string
		mappedModel string
		enabled     bool
		wantPhase   bool
	}{
		{name: "switch off OpenAI GPT", platform: PlatformOpenAI, mappedModel: "gpt-5.5"},
		{name: "switch on OpenAI GPT", platform: PlatformOpenAI, mappedModel: "gpt-5.5", enabled: true, wantPhase: true},
		{name: "switch on OpenAI foreign model", platform: PlatformOpenAI, mappedModel: "grok-4", enabled: true},
		{name: "switch on OpenAI non-reasoning GPT4", platform: PlatformOpenAI, mappedModel: "gpt-4o", enabled: true},
		{name: "switch on Grok platform with GPT model", platform: PlatformGrok, mappedModel: "gpt-5.5", enabled: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := []byte(openAIMessagesPhaseFixture)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")
			account := rawGPT56ResponsesAPIKeyAccount("claude-sonnet-4-5", tt.mappedModel)
			account.Platform = tt.platform
			upstream := &httpUpstreamRecorder{resp: openAICompatSSECompletedResponse("resp_phase", tt.mappedModel)}
			svc := &OpenAIGatewayService{
				httpUpstream: upstream,
				cfg: &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}},
					Gateway: config.GatewayConfig{OpenAIMessagesAssistantPhaseEnabled: tt.enabled}},
			}

			_, err := svc.ForwardAsAnthropic(context.Background(), c, account, body, "", "")
			require.NoError(t, err)
			require.NotEmpty(t, upstream.lastBody)
			phases := gjson.GetBytes(upstream.lastBody, `input.#(role=="assistant")#.phase`)
			if !tt.wantPhase {
				require.NotContains(t, string(upstream.lastBody), `"phase"`, "unexpected phase in selected destination request")
				return
			}
			require.Len(t, phases.Array(), 2, "request: %s", upstream.lastBody)
			require.Equal(t, "commentary", phases.Array()[0].String())
			require.Equal(t, "final_answer", phases.Array()[1].String())
			require.False(t, gjson.GetBytes(upstream.lastBody, `input.#(type=="function_call").phase`).Exists())
		})
	}
}
