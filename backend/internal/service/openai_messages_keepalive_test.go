package service

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const messagesKeepalivePing = "event: ping\ndata: {\"type\":\"ping\"}\n\n"

const messagesKeepaliveTerminal = `{"type":"response.completed","response":{"id":"resp_tool","status":"completed","output":[],"usage":{"input_tokens":17,"output_tokens":4}}}`

type messagesKeepaliveResult struct {
	result *OpenAIForwardResult
	err    error
}

type messagesKeepaliveFlush struct {
	at   time.Time
	body string
}

func startMessagesKeepaliveTest(cfg config.GatewayConfig, recorder *openAIResponseFlushRecorder, reader io.ReadCloser) (<-chan messagesKeepaliveResult, func() []messagesKeepaliveFlush) {
	flushed := make([]messagesKeepaliveFlush, 0)
	stopDrain := make(chan struct{})
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		for {
			select {
			case <-recorder.flushEvents:
				body, _ := recorder.snapshot()
				flushed = append(flushed, messagesKeepaliveFlush{at: time.Now(), body: body})
			case <-stopDrain:
				return
			}
		}
	}()
	resultCh := make(chan messagesKeepaliveResult, 1)
	go func() {
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: cfg}}
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: reader}
		result, err := svc.handleAnthropicStreamingResponse(resp, c, &Account{Platform: PlatformOpenAI}, "gpt-5.5", "gpt-5.5", "gpt-5.5", time.Now())
		resultCh <- messagesKeepaliveResult{result: result, err: err}
	}()
	return resultCh, func() []messagesKeepaliveFlush {
		close(stopDrain)
		<-drained
		return flushed
	}
}

func writeMessagesKeepaliveEvent(w *io.PipeWriter, event string) error {
	_, err := io.WriteString(w, "data: "+event+"\n\n")
	return err
}

func TestOpenAIMessagesKeepalive_BufferedToolArguments(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reader, writer := io.Pipe()
		recorder := newOpenAIResponseFlushRecorder()
		resultCh, stopDrain := startMessagesKeepaliveTest(config.GatewayConfig{StreamKeepaliveInterval: 1, StreamDataIntervalTimeout: 180}, recorder, reader)
		producerDone := make(chan error, 1)
		releaseTool := make(chan struct{})
		const openingArgs = `{"file_path":"/tmp/out","content":"`
		const closingArgs = `"}`
		toolArguments := openingArgs + strings.Repeat("x", 1910) + closingArgs
		toolDelta := func(fragment string) string {
			payload, err := json.Marshal(map[string]any{"type": "response.function_call_arguments.delta", "output_index": 0, "delta": fragment})
			require.NoError(t, err)
			return string(payload)
		}
		openingDelta := toolDelta(openingArgs)
		fragmentDelta := toolDelta("x")
		closingDelta := toolDelta(closingArgs)
		toolDone, err := json.Marshal(map[string]any{
			"type": "response.output_item.done", "output_index": 0,
			"item": map[string]any{"type": "function_call", "name": "Write", "call_id": "call_write", "arguments": toolArguments},
		})
		require.NoError(t, err)
		go func() {
			for _, event := range []string{
				`{"type":"response.created","response":{"id":"resp_tool","model":"gpt-5.5"}}`,
				`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","name":"Write","call_id":"call_write"}}`,
				openingDelta,
			} {
				if err := writeMessagesKeepaliveEvent(writer, event); err != nil {
					producerDone <- err
					return
				}
			}
			for range 1910 {
				if err := writeMessagesKeepaliveEvent(writer, fragmentDelta); err != nil {
					producerDone <- err
					return
				}
				time.Sleep(100 * time.Millisecond)
			}
			<-releaseTool
			for _, event := range []string{
				closingDelta,
				string(toolDone),
				messagesKeepaliveTerminal,
			} {
				if err := writeMessagesKeepaliveEvent(writer, event); err != nil {
					producerDone <- err
					return
				}
			}
			producerDone <- writer.Close()
		}()
		// All pipes and goroutines live in this bubble; cleanup runs even if an assertion fails.
		released, producerJoined, handlerJoined, drainStopped := false, false, false, false
		defer func() {
			if !released {
				close(releaseTool)
			}
			_ = reader.Close()
			_ = writer.Close()
			if !producerJoined {
				<-producerDone
			}
			if !handlerJoined {
				<-resultCh
			}
			if !drainStopped {
				stopDrain()
			}
		}()
		time.Sleep(192 * time.Second)
		synctest.Wait()
		observationEnd := time.Now()
		body, snapshots := recorder.snapshot()
		require.Greater(t, strings.Count(body, messagesKeepalivePing), 90, "buffered upstream fragments must not suppress downstream pings")
		require.NotContains(t, body, "content_block_start", "tool arguments must remain buffered before the item closes")
		require.NotContains(t, body, `"partial_json"`, "never expose partial tool arguments")
		for _, snapshot := range snapshots {
			require.True(t, strings.HasSuffix(snapshot, "\n\n"), "flush only complete SSE frames")
		}
		close(releaseTool)
		released = true
		// The completion and usage must be read before shutting down the upstream body.
		producerErr := <-producerDone
		producerJoined = true
		require.NoError(t, producerErr)
		result := <-resultCh
		handlerJoined = true
		require.NoError(t, result.err)
		require.Equal(t, 17, result.result.Usage.InputTokens)
		require.Equal(t, 4, result.result.Usage.OutputTokens)
		body, _ = recorder.snapshot()
		require.Contains(t, body, `"type":"message_start"`)
		require.Contains(t, body, `"type":"message_stop"`)
		require.Contains(t, body, `"stop_reason":"tool_use"`)
		require.Less(t, strings.Index(body, "event: message_start"), strings.Index(body, "event: content_block_start"))
		require.Less(t, strings.Index(body, "event: content_block_start"), strings.Index(body, "event: content_block_delta"))
		require.Less(t, strings.Index(body, "event: content_block_delta"), strings.Index(body, "event: content_block_stop"))
		require.Less(t, strings.Index(body, "event: content_block_stop"), strings.Index(body, "event: message_stop"))
		var inputJSON string
		for _, frame := range strings.Split(body, "\n\n") {
			if !strings.HasPrefix(frame, "event: content_block_delta\n") {
				continue
			}
			var event struct {
				Delta struct {
					PartialJSON string `json:"partial_json"`
				} `json:"delta"`
			}
			require.NoError(t, json.Unmarshal([]byte(strings.TrimPrefix(frame, "event: content_block_delta\ndata: ")), &event))
			inputJSON = event.Delta.PartialJSON
		}
		require.JSONEq(t, toolArguments, inputJSON)
		for _, frame := range strings.Split(strings.TrimSuffix(body, "\n\n"), "\n\n") {
			lines := strings.Split(frame, "\n")
			require.Len(t, lines, 2, "every downstream frame must be a complete SSE event")
			require.True(t, strings.HasPrefix(lines[0], "event: "))
			require.True(t, strings.HasPrefix(lines[1], "data: "))
			require.True(t, json.Valid([]byte(strings.TrimPrefix(lines[1], "data: "))))
		}
		flushes := stopDrain()
		drainStopped = true
		require.NotEmpty(t, flushes)
		lastPing := flushes[0].at
		pingCount := 0
		for _, flush := range flushes {
			if !strings.HasSuffix(flush.body, messagesKeepalivePing) {
				continue
			}
			require.LessOrEqual(t, flush.at.Sub(lastPing), 2200*time.Millisecond, "ping gaps must be <=2 ticker intervals plus 200ms virtual scheduling allowance")
			if pingCount > 0 {
				require.GreaterOrEqual(t, flush.at.Sub(lastPing), time.Second, "pings must be paced rather than sent every upstream fragment")
			}
			lastPing = flush.at
			pingCount++
		}
		require.Greater(t, pingCount, 90)
		require.LessOrEqual(t, observationEnd.Sub(lastPing), 2200*time.Millisecond)
	})
}

func TestOpenAIMessagesKeepalive_UpstreamStallStillTimesOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reader, writer := io.Pipe()
		recorder := newOpenAIResponseFlushRecorder()
		resultCh, stopDrain := startMessagesKeepaliveTest(config.GatewayConfig{StreamKeepaliveInterval: 1, StreamDataIntervalTimeout: 5}, recorder, reader)
		defer func() {
			_ = reader.Close()
			_ = writer.Close()
			stopDrain()
		}()
		time.Sleep(6 * time.Second)
		result := <-resultCh
		require.ErrorContains(t, result.err, "stream data interval timeout")
		require.NotNil(t, result.result)
		body, _ := recorder.snapshot()
		require.GreaterOrEqual(t, strings.Count(body, messagesKeepalivePing), 3)
		require.NotContains(t, body, "message_start")
	})
}

func TestOpenAIMessagesKeepalive_VisibleOutputSuppressesPings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reader, writer := io.Pipe()
		recorder := newOpenAIResponseFlushRecorder()
		resultCh, stopDrain := startMessagesKeepaliveTest(config.GatewayConfig{StreamKeepaliveInterval: 1, StreamDataIntervalTimeout: 5}, recorder, reader)
		producerDone := make(chan error, 1)
		go func() {
			for _, event := range []string{
				`{"type":"response.created","response":{"id":"resp_text","model":"gpt-5.5"}}`,
				`{"type":"response.output_item.added","output_index":0,"item":{"type":"message","role":"assistant"}}`,
			} {
				if err := writeMessagesKeepaliveEvent(writer, event); err != nil {
					producerDone <- err
					return
				}
			}
			for range 16 {
				if err := writeMessagesKeepaliveEvent(writer, `{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"a"}`); err != nil {
					producerDone <- err
					return
				}
				time.Sleep(300 * time.Millisecond)
			}
			producerDone <- writeMessagesKeepaliveEvent(writer, messagesKeepaliveTerminal)
		}()
		defer func() {
			_ = reader.Close()
			_ = writer.Close()
			stopDrain()
		}()
		require.NoError(t, <-producerDone)
		result := <-resultCh
		require.NoError(t, result.err)
		body, _ := recorder.snapshot()
		require.Contains(t, body, "text_delta")
		require.NotContains(t, body, messagesKeepalivePing, "regular flushed output suppresses redundant pings")
	})
}

func TestOpenAIMessagesKeepalive_WriteFailureDrainsUsage(t *testing.T) {
	for _, tt := range []struct {
		name       string
		pingFailed bool
	}{
		{name: "ping write", pingFailed: true},
		{name: "delta write"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				reader, writer := io.Pipe()
				recorder := newOpenAIResponseFlushRecorder()
				if tt.pingFailed {
					recorder.failAfterWrites = 0
				} else {
					recorder.failAfterWrites = 1
				}
				resultCh, stopDrain := startMessagesKeepaliveTest(config.GatewayConfig{StreamKeepaliveInterval: 1, StreamDataIntervalTimeout: 5}, recorder, reader)
				defer func() {
					_ = reader.Close()
					_ = writer.Close()
					stopDrain()
				}()
				if tt.pingFailed {
					time.Sleep(2 * time.Second)
				} else {
					require.NoError(t, writeMessagesKeepaliveEvent(writer, `{"type":"response.created","response":{"id":"resp_text"}}`))
					synctest.Wait()
					require.NoError(t, writeMessagesKeepaliveEvent(writer, `{"type":"response.output_item.added","output_index":0,"item":{"type":"message","role":"assistant"}}`))
					require.NoError(t, writeMessagesKeepaliveEvent(writer, `{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"hello"}`))
					require.NoError(t, writeMessagesKeepaliveEvent(writer, `{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"not delivered"}`))
				}
				require.NoError(t, writeMessagesKeepaliveEvent(writer, messagesKeepaliveTerminal))
				result := <-resultCh
				require.NoError(t, result.err)
				require.True(t, result.result.ClientDisconnect)
				require.Equal(t, 17, result.result.Usage.InputTokens)
				require.Equal(t, 4, result.result.Usage.OutputTokens)
				body, _ := recorder.snapshot()
				if tt.pingFailed {
					require.Empty(t, body)
				} else {
					require.Contains(t, body, "message_start")
					require.Contains(t, body, `"text":"hello"`)
					require.NotContains(t, body, "not delivered")
				}
			})
		})
	}
}

func TestOpenAIMessagesKeepalive_TerminalAndReadCancellation(t *testing.T) {
	for _, tt := range []struct {
		name         string
		event        string
		closeBody    bool
		wantFailover bool
		wantErr      string
	}{
		{name: "complete after ping", event: messagesKeepaliveTerminal},
		{name: "failed after ping", event: `{"type":"response.failed","response":{"id":"resp_failed","error":{"code":"invalid_request","message":"bad request"},"usage":{"input_tokens":17,"output_tokens":4}}}`, wantErr: "upstream response failed"},
		{name: "EOF missing terminal", closeBody: true, wantFailover: true},
		{name: "malformed terminal", event: `{"type":"response.completed"`, closeBody: true, wantFailover: true},
		{name: "read canceled", wantErr: "stream usage incomplete"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				reader, writer := io.Pipe()
				recorder := newOpenAIResponseFlushRecorder()
				resultCh, stopDrain := startMessagesKeepaliveTest(config.GatewayConfig{StreamKeepaliveInterval: 1}, recorder, reader)
				defer func() {
					_ = reader.Close()
					_ = writer.Close()
					stopDrain()
				}()
				time.Sleep(2 * time.Second)
				if tt.event != "" {
					require.NoError(t, writeMessagesKeepaliveEvent(writer, tt.event))
				}
				if tt.closeBody {
					require.NoError(t, writer.Close())
				} else if tt.event == "" {
					require.NoError(t, reader.CloseWithError(io.ErrUnexpectedEOF))
				}
				result := <-resultCh
				if tt.wantFailover {
					var failover *UpstreamFailoverError
					require.ErrorAs(t, result.err, &failover)
					require.Equal(t, http.StatusBadGateway, failover.StatusCode)
					require.Contains(t, string(failover.ResponseBody), "ended before a terminal event")
				} else if tt.wantErr == "" {
					require.NoError(t, result.err)
				} else {
					require.ErrorContains(t, result.err, tt.wantErr)
				}
				if tt.event != "" && !tt.closeBody {
					require.Equal(t, 17, result.result.Usage.InputTokens)
				}
				body, _ := recorder.snapshot()
				require.True(t, strings.HasPrefix(body, messagesKeepalivePing+messagesKeepalivePing), "existing pings precede message_start")
				if tt.event == messagesKeepaliveTerminal {
					require.Less(t, strings.Index(body, "event: ping"), strings.Index(body, "event: message_start"))
				}
			})
		})
	}
}

func TestOpenAIMessagesKeepalive_Disabled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reader, writer := io.Pipe()
		recorder := newOpenAIResponseFlushRecorder()
		resultCh, stopDrain := startMessagesKeepaliveTest(config.GatewayConfig{StreamDataIntervalTimeout: 3}, recorder, reader)
		defer func() {
			_ = reader.Close()
			_ = writer.Close()
			stopDrain()
		}()
		time.Sleep(4 * time.Second)
		result := <-resultCh
		require.ErrorContains(t, result.err, "stream data interval timeout")
		body, snapshots := recorder.snapshot()
		require.NotContains(t, body, messagesKeepalivePing)
		require.Empty(t, snapshots)
	})
}

func TestOpenAIMessagesKeepalive_BufferedToolAfterContent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reader, writer := io.Pipe()
		recorder := newOpenAIResponseFlushRecorder()
		resultCh, stopDrain := startMessagesKeepaliveTest(config.GatewayConfig{StreamKeepaliveInterval: 1}, recorder, reader)
		defer func() {
			_ = reader.Close()
			_ = writer.Close()
			stopDrain()
		}()
		for _, event := range []string{
			`{"type":"response.created","response":{"id":"resp_text"}}`,
			`{"type":"response.output_text.delta","output_index":0,"delta":"I will write the file."}`,
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"message"}}`,
			`{"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","call_id":"call_write","name":"Write"}}`,
			`{"type":"response.function_call_arguments.delta","output_index":1,"delta":"{\"content\":\""}`,
		} {
			require.NoError(t, writeMessagesKeepaliveEvent(writer, event))
		}
		synctest.Wait()
		for range 12 {
			time.Sleep(250 * time.Millisecond)
			require.NoError(t, writeMessagesKeepaliveEvent(writer, `{"type":"response.function_call_arguments.delta","output_index":1,"delta":"x"}`))
		}
		synctest.Wait()
		body, _ := recorder.snapshot()
		require.Contains(t, body, "I will write the file.")
		require.GreaterOrEqual(t, strings.Count(body, messagesKeepalivePing), 2)
		require.NotContains(t, body, `"type":"tool_use"`)
		require.NoError(t, writeMessagesKeepaliveEvent(writer, `{"type":"response.output_item.done","output_index":1,"item":{"type":"function_call","call_id":"call_write","name":"Write","arguments":"{\"content\":\"xxxxxxxxxxxx\"}"}}`))
		require.NoError(t, writeMessagesKeepaliveEvent(writer, messagesKeepaliveTerminal))
		result := <-resultCh
		require.NoError(t, result.err)
		body, _ = recorder.snapshot()
		require.Equal(t, 1, strings.Count(body, `"type":"input_json_delta"`))
		require.Contains(t, body, `"stop_reason":"tool_use"`)
	})
}

func TestReviewF10DisconnectedDrainIgnoresConversionError(t *testing.T) {
	recorder := newOpenAIResponseFlushRecorder()
	recorder.failAfterWrites = 0
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	stream := []string{
		`{"type":"response.created","response":{"id":"resp_text"}}`,
		`{"type":"response.output_text.delta","delta":"client is gone"}`,
		`{"type":"response.output_text.delta","output_index":-1,"delta":"conversion would fail"}`,
		messagesKeepaliveTerminal,
	}
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader("data: " + strings.Join(stream, "\n\ndata: ") + "\n\n"))}
	svc := &OpenAIGatewayService{}
	result, err := svc.handleAnthropicStreamingResponse(resp, c, &Account{Platform: PlatformOpenAI}, "gpt-5.5", "gpt-5.5", "gpt-5.5", time.Now())
	require.NoError(t, err)
	require.True(t, result.ClientDisconnect)
	require.Equal(t, 17, result.Usage.InputTokens)
	require.Equal(t, 4, result.Usage.OutputTokens)
}
