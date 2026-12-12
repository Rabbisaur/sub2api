package apicompat

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResToAnthFuncArgsDelta_ReadToolWaitsForCompleteJSON(t *testing.T) {
	state := NewResponsesEventToAnthropicState()
	ResponsesEventToAnthropicEvents(responsesCreated(), state)
	assert.Empty(t, ResponsesEventToAnthropicEvents(&ResponsesStreamEvent{
		Type: "response.output_item.added", Item: &ResponsesOutput{Type: "function_call", Name: "Read", CallID: "call_read"},
	}, state))
	for _, delta := range []string{`{"file_path":"/tmp/te`, `st.go","pages":""}`} {
		assert.Empty(t, ResponsesEventToAnthropicEvents(&ResponsesStreamEvent{Type: "response.function_call_arguments.delta", Delta: delta}, state))
	}
	assert.Empty(t, ResponsesEventToAnthropicEvents(&ResponsesStreamEvent{Type: "response.function_call_arguments.done", Arguments: `{"file_path":"/tmp/test.go","pages":""}`}, state))
	done := &ResponsesStreamEvent{Type: "response.output_item.done", Item: &ResponsesOutput{Type: "function_call", Name: "Read", CallID: "call_read", Arguments: `{"file_path":"/tmp/test.go","pages":""}`}}
	events := ResponsesEventToAnthropicEvents(done, state)
	require.NoError(t, state.Err)
	require.Len(t, events, 3)
	assert.Equal(t, "content_block_start", events[0].Type)
	assert.Equal(t, "input_json_delta", events[1].Delta.Type)
	assert.JSONEq(t, `{"file_path":"/tmp/test.go"}`, events[1].Delta.PartialJSON)
	assert.Equal(t, "content_block_stop", events[2].Type)
	assert.Empty(t, ResponsesEventToAnthropicEvents(done, state), "duplicate done must be idempotent")
}

func TestResponsesEventToAnthropicEvents_ReadToolWithoutArgumentsDoneClosesOnCompleted(t *testing.T) {
	state := NewResponsesEventToAnthropicState()
	ResponsesEventToAnthropicEvents(&ResponsesStreamEvent{Type: "response.created", Response: &ResponsesResponse{ID: "resp_read", Model: "gpt-5.5"}}, state)
	assert.Empty(t, ResponsesEventToAnthropicEvents(&ResponsesStreamEvent{Type: "response.output_item.added", Item: &ResponsesOutput{Type: "function_call", CallID: "call_read", Name: "Read"}}, state))
	assert.Empty(t, ResponsesEventToAnthropicEvents(&ResponsesStreamEvent{Type: "response.function_call_arguments.delta", Delta: `{"file_path":"/tmp/test.go","pages":""}`}, state))
	events := ResponsesEventToAnthropicEvents(&ResponsesStreamEvent{Type: "response.completed", Response: &ResponsesResponse{Status: "completed"}}, state)
	require.NoError(t, state.Err)
	require.Zero(t, state.pendingBytes)
	require.Len(t, events, 5)
	assert.JSONEq(t, `{"file_path":"/tmp/test.go"}`, events[1].Delta.PartialJSON)
	assert.Equal(t, "tool_use", events[3].Delta.StopReason)
	assert.Equal(t, "message_stop", events[4].Type)
	assert.Empty(t, FinalizeResponsesAnthropicStream(state))
}

func TestResToAnthFuncArgsDelta_NonReadToolWaitsForCompleteItem(t *testing.T) {
	state := NewResponsesEventToAnthropicState()
	ResponsesEventToAnthropicEvents(responsesCreated(), state)
	assert.Empty(t, ResponsesEventToAnthropicEvents(&ResponsesStreamEvent{Type: "response.output_item.added", Item: &ResponsesOutput{Type: "function_call", Name: "Write", CallID: "call_write"}}, state))
	assert.Empty(t, ResponsesEventToAnthropicEvents(&ResponsesStreamEvent{Type: "response.function_call_arguments.delta", Delta: `{"file_path":"/tmp/out`}, state))
	events := ResponsesEventToAnthropicEvents(&ResponsesStreamEvent{Type: "response.output_item.done", Item: &ResponsesOutput{Type: "function_call", Name: "Write", CallID: "call_write", Arguments: `{"file_path":"/tmp/out"}`}}, state)
	require.NoError(t, state.Err)
	require.Len(t, events, 3)
	assert.Equal(t, `{"file_path":"/tmp/out"}`, events[1].Delta.PartialJSON)
	requireAnthropicBlockLifecycle(t, events)
}
