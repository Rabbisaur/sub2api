package apicompat

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBridgeActiveHeadReversedArrival(t *testing.T) {
	got, state := bridgeConvert(t,
		ResponsesStreamEvent{Type: "response.output_item.done", OutputIndex: 1, Item: &ResponsesOutput{Type: "message", ID: "second", Content: []ResponsesContentPart{{Type: "output_text", Text: "second"}}}},
		ResponsesStreamEvent{Type: "response.output_item.done", OutputIndex: 0, Item: &ResponsesOutput{Type: "message", Content: []ResponsesContentPart{{Type: "output_text", Text: "first"}}}},
	)
	require.NoError(t, state.Err)
	_, values := bridgeBlockSequence(t, got)
	require.Equal(t, []string{"first", "second"}, values)
}

func TestBridgeActiveHeadRawSignature(t *testing.T) {
	const signature = "  gAAAAopaque\t "
	got, state := bridgeConvert(t, ResponsesStreamEvent{Type: "response.output_item.done", Item: &ResponsesOutput{Type: "reasoning", EncryptedContent: signature}})
	require.NoError(t, state.Err)
	_, values := bridgeBlockSequence(t, got)
	require.Equal(t, []string{signature}, values)
}

func TestBridgeActiveHeadFinalArgumentsAuthoritative(t *testing.T) {
	got, state := bridgeConvert(t,
		ResponsesStreamEvent{Type: "response.output_item.added", Item: &ResponsesOutput{Type: "function_call", Name: "Edit", CallID: "call_a"}},
		ResponsesStreamEvent{Type: "response.function_call_arguments.done", Arguments: `{"a":1}`},
		ResponsesStreamEvent{Type: "response.output_item.done", Item: &ResponsesOutput{Type: "function_call", Name: "Edit", CallID: "call_a", Arguments: `{"a":2}`}},
	)
	require.NoError(t, state.Err)
	_, values := bridgeBlockSequence(t, got)
	require.Equal(t, []string{`{"a":2}`}, values)
}

func TestBridgeActiveHeadRejectsNonObject(t *testing.T) {
	for _, args := range []string{`null`, `[]`, `"text"`, `1`, `true`} {
		t.Run(args, func(t *testing.T) {
			got, state := bridgeConvert(t, ResponsesStreamEvent{Type: "response.output_item.done", Item: &ResponsesOutput{Type: "function_call", Status: "completed", Name: "Edit", CallID: "call_a", Arguments: args}})
			require.Error(t, state.Err)
			require.Empty(t, got)
		})
	}
}

func TestBridgeActiveHeadFailureCannotPromoteTool(t *testing.T) {
	for _, terminal := range []string{"response.failed", "response.incomplete"} {
		got, state := bridgeConvert(t, ResponsesStreamEvent{Type: terminal, Response: &ResponsesResponse{Status: "completed", Output: []ResponsesOutput{{Type: "function_call", Name: "Edit", CallID: "call_a", Arguments: `{}`}}}})
		require.NoError(t, state.Err)
		for _, evt := range got {
			if evt.ContentBlock != nil {
				require.NotEqual(t, "tool_use", evt.ContentBlock.Type)
			}
		}
	}
}

func TestBridgeActiveHeadTerminalOnlyStartsMessage(t *testing.T) {
	got, state := bridgeConvert(t, ResponsesStreamEvent{Type: "response.completed", Response: &ResponsesResponse{ID: "resp_a", Status: "completed", Output: responsesMessageOutput("hello")}})
	require.NoError(t, state.Err)
	require.NotEmpty(t, got)
	require.Equal(t, "message_start", got[0].Type)
	require.Equal(t, "resp_a", got[0].Message.ID)
}

func TestBridgeActiveHeadPendingReleased(t *testing.T) {
	state := NewResponsesEventToAnthropicState()
	chunk := strings.Repeat("x", 1<<20)
	for i := 0; i < 12; i++ {
		events := ResponsesEventToAnthropicEvents(&ResponsesStreamEvent{Type: "response.output_text.delta", Delta: chunk}, state)
		require.NoError(t, state.Err, "active output must not count as queued data")
		require.NotEmpty(t, events)
	}
}

func TestBridgeActiveHeadCustomDuplicateDone(t *testing.T) {
	got, state := bridgeConvert(t,
		ResponsesStreamEvent{Type: "response.custom_tool_call_input.delta", Delta: "raw\npatch"},
		ResponsesStreamEvent{Type: "response.custom_tool_call_input.done", Input: "raw\npatch"},
		ResponsesStreamEvent{Type: "response.custom_tool_call_input.done", Input: "raw\npatch"},
		ResponsesStreamEvent{Type: "response.output_item.done", Item: &ResponsesOutput{Type: "custom_tool_call", Name: "apply_patch", CallID: "call_a", Input: "raw\npatch"}},
	)
	requireBridgeCustomTool(t, got, state, "call_a", "raw\npatch")
	require.Zero(t, state.pendingBytes)
}

func TestBridgeActiveHeadIncompleteItemCannotExecute(t *testing.T) {
	for _, status := range []string{"in_progress", "incomplete", "failed", "cancelled"} {
		got, state := bridgeConvert(t, ResponsesStreamEvent{Type: "response.output_item.done", Item: &ResponsesOutput{Type: "function_call", Status: status, Name: "Edit", CallID: "call_a", Arguments: `{}`}})
		require.NoError(t, state.Err)
		require.Empty(t, got, status)
	}
}

func TestBridgeActiveHeadTerminalTypesAreExact(t *testing.T) {
	state := NewResponsesEventToAnthropicState()
	for _, event := range []string{"response.output_text.done", "response.reasoning_text.done", "response.function_call_arguments.done"} {
		ResponsesEventToAnthropicEvents(&ResponsesStreamEvent{Type: event, OutputIndex: 1, Arguments: `{}`}, state)
		require.False(t, state.MessageStopSent, event)
	}
}

func TestBridgeActiveHeadUsageBeforeOverflow(t *testing.T) {
	state := NewResponsesEventToAnthropicState()
	ResponsesEventToAnthropicEvents(&ResponsesStreamEvent{Type: "response.created", Response: &ResponsesResponse{Usage: &ResponsesUsage{InputTokens: 41}}}, state)
	ResponsesEventToAnthropicEvents(&ResponsesStreamEvent{Type: "response.output_text.delta", OutputIndex: 1, Delta: strings.Repeat("x", responsesPendingLimit+1), Usage: &ResponsesUsage{InputTokens: 42, OutputTokens: 3}}, state)
	require.Error(t, state.Err)
	require.Equal(t, 42, state.InputTokens)
	require.Equal(t, 3, state.OutputTokens)
	require.Empty(t, state.items)
}

func TestBridgeActiveHeadCompletedItemsReleasePending(t *testing.T) {
	state := NewResponsesEventToAnthropicState()
	ResponsesEventToAnthropicEvents(responsesCreated(), state)
	for index := 0; index < 12; index++ {
		args := `{"x":"` + strings.Repeat("x", 1<<20) + `"}`
		events := ResponsesEventToAnthropicEvents(&ResponsesStreamEvent{Type: "response.output_item.done", OutputIndex: index, Item: &ResponsesOutput{Type: "function_call", Name: "Edit", CallID: "call_" + strconv.Itoa(index), Arguments: args}}, state)
		require.NoError(t, state.Err)
		require.Len(t, events, 3)
		require.Zero(t, state.pendingBytes)
	}
}

func TestBridgeActiveHeadWrapsFreeformExecutableInput(t *testing.T) {
	got, state := bridgeConvert(t, ResponsesStreamEvent{Type: "response.output_item.done", Item: &ResponsesOutput{Type: "custom_tool_call", Name: "apply_patch", CallID: "call_a", Input: "raw patch"}})
	requireBridgeCustomTool(t, got, state, "call_a", "raw patch")
}

func TestBridgeActiveHeadRejectsChangedToolName(t *testing.T) {
	got, state := bridgeConvert(t,
		ResponsesStreamEvent{Type: "response.output_item.added", Item: &ResponsesOutput{Type: "function_call", ID: "fc_a", Name: "Read", CallID: "call_a"}},
		ResponsesStreamEvent{Type: "response.output_item.done", Item: &ResponsesOutput{Type: "function_call", ID: "fc_a", Name: "Write", CallID: "call_a", Arguments: `{}`}},
	)
	require.Error(t, state.Err)
	require.Empty(t, got)
}

func TestBridgeActiveHeadReplacementNotDoubleCounted(t *testing.T) {
	state := NewResponsesEventToAnthropicState()
	args := `{"x":"` + strings.Repeat("x", 5<<20) + `"}`
	for i := 0; i < 3; i++ {
		ResponsesEventToAnthropicEvents(&ResponsesStreamEvent{Type: "response.function_call_arguments.done", OutputIndex: 1, Arguments: args}, state)
		require.NoError(t, state.Err)
	}
}

func TestBridgeTerminalNativeSearchAndReasoningUsage(t *testing.T) {
	got, state := bridgeConvert(t, ResponsesStreamEvent{Type: "response.completed", Response: &ResponsesResponse{
		Status: "completed",
		Output: []ResponsesOutput{
			{Type: "tool_search_call", Status: "completed", CallID: "call_search", Arguments: `{"query":"docs"}`},
			{Type: "web_search_call", Status: "in_progress", ID: "unfinished"},
		},
		Usage: &ResponsesUsage{OutputTokens: 7, OutputTokensDetails: &ResponsesOutputTokensDetails{ReasoningTokens: 3}},
	}})
	require.NoError(t, state.Err)
	kinds, values := bridgeBlockSequence(t, got)
	require.Equal(t, []string{"tool_use:ToolSearch"}, kinds)
	require.Equal(t, []string{`{"query":"docs"}`}, values)
	require.Equal(t, "call_search", got[1].ContentBlock.ID)
	usage := got[len(got)-2].Usage
	require.Equal(t, 7, usage.OutputTokens)
	require.Equal(t, 3, usage.OutputTokensDetails.ThinkingTokens)
	require.True(t, usage.CacheCreationInputTokensPresent)
	require.True(t, usage.CacheReadInputTokensPresent)
	require.Equal(t, "tool_use", got[len(got)-2].Delta.StopReason)
}
