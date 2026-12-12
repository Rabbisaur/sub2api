package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const openAIMessagesReplayFixture = `{"model":"claude-sonnet-4-5","max_tokens":16,"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"checking","signature":"gAAAAABtest-ciphertext"},{"type":"text","text":"done"}]},{"role":"user","content":"next"}],"stream":false}`

func TestForwardAsAnthropicReasoningReplaySelectedDestination(t *testing.T) {
	tests := []struct {
		name          string
		platform      string
		alias         string
		mappedModel   string
		defaultMapped string
		enabled       bool
		wantReplay    bool
	}{
		{name: "disabled OpenAI GPT alias", platform: PlatformOpenAI, alias: "claude-sonnet-4-5", mappedModel: "gpt-5.5"},
		{name: "enabled OpenAI mapped GPT", platform: PlatformOpenAI, alias: "claude-sonnet-4-5", mappedModel: "gpt-5.5", enabled: true, wantReplay: true},
		{name: "enabled OpenAI dispatch mapping", platform: PlatformOpenAI, alias: "claude-sonnet-4-5", defaultMapped: "gpt-5.5", enabled: true, wantReplay: true},
		{name: "enabled selected account mapping overrides dispatch", platform: PlatformOpenAI, alias: "claude-sonnet-4-5", mappedModel: "grok-4", defaultMapped: "gpt-5.5", enabled: true},
		{name: "enabled selected account GPT overrides foreign dispatch", platform: PlatformOpenAI, alias: "claude-sonnet-4-5", mappedModel: "gpt-5.5", defaultMapped: "grok-4", enabled: true, wantReplay: true},
		{name: "enabled OpenAI foreign mapped model", platform: PlatformOpenAI, alias: "claude-sonnet-4-5", mappedModel: "grok-4", enabled: true},
		{name: "enabled OpenAI unknown mapped model", platform: PlatformOpenAI, alias: "claude-sonnet-4-5", mappedModel: "custom-model", enabled: true},
		{name: "enabled OpenAI open-weight GPT spelling", platform: PlatformOpenAI, alias: "claude-sonnet-4-5", mappedModel: "gpt-oss-120b", enabled: true},
		{name: "enabled OpenAI nonreasoning GPT4", platform: PlatformOpenAI, alias: "claude-sonnet-4-5", mappedModel: "gpt-4o", enabled: true},
		{name: "enabled OpenAI image model", platform: PlatformOpenAI, alias: "claude-sonnet-4-5", mappedModel: "gpt-image-2", enabled: true},
		{name: "enabled Grok selected GPT model", platform: PlatformGrok, alias: "claude-sonnet-4-5", mappedModel: "gpt-5.5", enabled: true},
		{name: "enabled GPT-looking incoming alias mapped foreign", platform: PlatformOpenAI, alias: "gpt-5.5", mappedModel: "grok-4", enabled: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := []byte(openAIMessagesReplayFixture)
			body = bytes.Replace(body, []byte("claude-sonnet-4-5"), []byte(tt.alias), 1)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")
			account := rawGPT56ResponsesAPIKeyAccount(tt.alias, tt.mappedModel)
			if tt.mappedModel == "" {
				delete(account.Credentials, "model_mapping")
			}
			account.Platform = tt.platform
			upstream := &httpUpstreamRecorder{resp: openAICompatSSECompletedResponse("resp_replay", tt.mappedModel)}
			svc := &OpenAIGatewayService{
				httpUpstream: upstream,
				cfg: &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}},
					Gateway: config.GatewayConfig{OpenAIMessagesReasoningReplayEnabled: tt.enabled}},
			}

			_, err := svc.ForwardAsAnthropic(context.Background(), c, account, body, "", tt.defaultMapped)
			require.NoError(t, err)
			require.NotEmpty(t, upstream.lastBody, "must check the selected upstream request, not only a policy helper")
			require.Equal(t, tt.wantReplay, bytes.Contains(upstream.lastBody, []byte(`"encrypted_content":"gAAAAABtest-ciphertext"`)),
				"unexpected encrypted reasoning in selected destination request: %s", upstream.lastBody)
			if tt.wantReplay {
				require.Equal(t, "gpt-5.5", gjson.GetBytes(upstream.lastBody, "model").String())
			}
		})
	}
}

func TestForwardAsAnthropicReasoningReplayRecomputedForEachAccountAttempt(t *testing.T) {
	body := []byte(openAIMessagesReplayFixture)
	attempts := []struct {
		account    *Account
		wantReplay bool
	}{
		{account: rawGPT56ResponsesAPIKeyAccount("claude-sonnet-4-5", "gpt-5.5"), wantReplay: true},
		{account: rawGPT56ResponsesAPIKeyAccount("claude-sonnet-4-5", "grok-4")},
		{account: rawGPT56ResponsesAPIKeyAccount("claude-sonnet-4-5", "gpt-5.5"), wantReplay: true},
	}
	upstreams := make([]*httpUpstreamRecorder, 0, len(attempts))
	for _, attempt := range attempts {
		require.Equal(t, []byte(openAIMessagesReplayFixture), body, "prior forwarding attempt must not mutate original request")
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
		upstream := &httpUpstreamRecorder{resp: openAICompatSSECompletedResponse("resp_attempt", "gpt-5.5")}
		svc := &OpenAIGatewayService{
			httpUpstream: upstream,
			cfg:          &config.Config{Gateway: config.GatewayConfig{OpenAIMessagesReasoningReplayEnabled: true}},
		}
		_, err := svc.ForwardAsAnthropic(context.Background(), c, attempt.account, body, "", "")
		require.NoError(t, err)
		require.Equal(t, attempt.wantReplay, bytes.Contains(upstream.lastBody, []byte(`"encrypted_content":"gAAAAABtest-ciphertext"`)))
		upstreams = append(upstreams, upstream)
	}
	require.Equal(t, upstreams[0].lastBody, upstreams[2].lastBody, "returning to GPT must restore the original request conversion")
	require.NotEqual(t, upstreams[0].lastBody, upstreams[1].lastBody, "foreign selected account must not reuse GPT replay")
}

func TestHandleAnthropicStreamingResponseConverterErrorKeepsUsage(t *testing.T) {
	for _, tt := range []struct {
		name          string
		priorOutput   string
		wantStreamErr bool
	}{
		{name: "error before output"},
		{name: "error after output", priorOutput: strings.Join([]string{
			`data: {"type":"response.created","response":{"id":"resp_error","model":"gpt-5.5"}}`,
			"",
			`data: {"type":"response.output_item.added","output_index":0,"item":{"type":"message","role":"assistant"}}`,
			"",
			`data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"hello"}`,
			"", "",
		}, "\n"), wantStreamErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := tt.priorOutput + strings.Join([]string{
				`data: {"type":"response.in_progress","response":{"usage":{"input_tokens":12,"output_tokens":3}}}`,
				"",
				`data: {"type":"response.output_item.added","output_index":1024,"item":{"type":"message","role":"assistant"}}`,
				"",
			}, "\n")
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(body)),
			}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			svc := &OpenAIGatewayService{cfg: &config.Config{}}
			result, err := svc.handleAnthropicStreamingResponse(resp, c, &Account{Platform: PlatformOpenAI}, "gpt-5.5", "gpt-5.5", "gpt-5.5", time.Now())
			require.ErrorContains(t, err, "conversion failed")
			require.NotNil(t, result)
			require.Equal(t, 12, result.Usage.InputTokens)
			require.Equal(t, 3, result.Usage.OutputTokens)
			require.Contains(t, rec.Body.String(), `"type":"error"`)
			if tt.wantStreamErr {
				require.Contains(t, rec.Body.String(), "event: error\n")
			} else {
				require.Equal(t, http.StatusBadGateway, rec.Code)
			}
		})
	}
}

func TestForwardAsAnthropicReplayKeepsConfiguredOutputFloor(t *testing.T) {
	for _, tt := range []struct {
		name      string
		minOutput int
		wantFloor int64
	}{
		{name: "configured floor", minOutput: 4096, wantFloor: 4096},
		{name: "unset floor uses default", minOutput: 0, wantFloor: 128},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := []byte(openAIMessagesReplayFixture)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
			upstream := &httpUpstreamRecorder{resp: openAICompatSSECompletedResponse("resp_floor", "gpt-5.5")}
			svc := &OpenAIGatewayService{
				httpUpstream: upstream,
				cfg: &config.Config{Gateway: config.GatewayConfig{
					OpenAIMessagesReasoningReplayEnabled: true,
					MinOutputTokens:                      tt.minOutput,
				}},
			}
			_, err := svc.ForwardAsAnthropic(context.Background(), c, rawGPT56ResponsesAPIKeyAccount("claude-sonnet-4-5", "gpt-5.5"), body, "", "")
			require.NoError(t, err)
			require.Equal(t, tt.wantFloor, gjson.GetBytes(upstream.lastBody, "max_output_tokens").Int(),
				"selected upstream request must carry the configured output floor: %s", upstream.lastBody)
			require.True(t, bytes.Contains(upstream.lastBody, []byte(`"encrypted_content":"gAAAAABtest-ciphertext"`)),
				"replay policy must survive alongside the output floor: %s", upstream.lastBody)
		})
	}
}

func TestHandleAnthropicStreamingResponseConverterErrorKeepsHeldHeadersPrivate(t *testing.T) {
	const body = "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_held\"}}\n\n" +
		"data: {\"type\":\"response.output_item.added\",\"output_index\":1024}\n\n"
	for _, pingSent := range []bool{false, true} {
		t.Run(map[bool]string{false: "uncommitted", true: "after ping"}[pingSent], func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			if pingSent {
				setSSEHeaders(c)
				n, err := io.WriteString(c.Writer, "event: ping\ndata: {\"type\":\"ping\"}\n\n")
				require.NoError(t, err)
				recordOpenAIStreamKeepaliveBytes(c, n)
				c.Writer.Flush()
			}
			cfg := &config.Config{}
			cfg.Security.ResponseHeaders = config.ResponseHeaderConfig{Enabled: true, AdditionalAllowed: []string{"X-Request-Id"}}
			svc := &OpenAIGatewayService{cfg: cfg, responseHeaderFilter: compileResponseHeaderFilter(cfg)}
			resp := &http.Response{Header: http.Header{"X-Request-Id": {"private-account"}}, Body: io.NopCloser(strings.NewReader(body))}
			_, err := svc.handleAnthropicStreamingResponse(resp, c, &Account{Platform: PlatformOpenAI}, "gpt-5.5", "gpt-5.5", "gpt-5.5", time.Now())
			require.ErrorContains(t, err, "conversion failed")
			var failover *UpstreamFailoverError
			require.NotErrorAs(t, err, &failover)
			require.Empty(t, rec.Header().Get("X-Request-Id"))
			require.NotContains(t, rec.Body.String(), "message_start")
			if pingSent {
				require.Equal(t, http.StatusOK, rec.Code)
				require.Contains(t, rec.Body.String(), "event: error\n")
			} else {
				require.Equal(t, http.StatusBadGateway, rec.Code)
				require.Equal(t, "error", gjson.Get(rec.Body.String(), "type").String())
			}
		})
	}
}
