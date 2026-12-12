package apicompat

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func reviewItem(stage string, index int, item ResponsesOutput) ResponsesStreamEvent {
	return ResponsesStreamEvent{Type: "response.output_item." + stage, OutputIndex: index, Item: &item}
}

func reviewTerminal(output ...ResponsesOutput) ResponsesStreamEvent {
	return ResponsesStreamEvent{Type: "response.completed", Response: &ResponsesResponse{Status: "completed", Output: output}}
}

func reviewConvert(t *testing.T, events ...ResponsesStreamEvent) ([]AnthropicStreamEvent, *ResponsesEventToAnthropicState) {
	t.Helper()
	got, state := bridgeConvert(t, events...)
	require.Zero(t, state.pendingBytes)
	return got, state
}

func TestReviewF1TerminalIdentity(t *testing.T) {
	call := ResponsesOutput{Type: "function_call", ID: "fc1", CallID: "call_a", Name: "Read", Arguments: `{}`}
	answer := responsesMessageOutput("answer")[0]
	answer.ID = "msg1"
	for _, tc := range []struct {
		name   string
		index  int
		item   ResponsesOutput
		output []ResponsesOutput
		value  string
	}{
		{"shifted call", 0, call, []ResponsesOutput{{Type: "reasoning"}, call}, `{}`},
		{"gap call", 1, call, []ResponsesOutput{call}, `{}`},
		{"shifted message", 0, answer, []ResponsesOutput{{Type: "reasoning"}, answer}, "answer"},
		{"duplicate terminal call IDs", 0, call, []ResponsesOutput{call, {Type: "function_call", ID: "other", CallID: call.CallID, Name: call.Name}}, `{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, state := reviewConvert(t, *responsesCreated(), reviewItem("done", tc.index, tc.item), reviewTerminal(tc.output...))
			require.NoError(t, state.Err)
			_, values := bridgeBlockSequence(t, got)
			require.Equal(t, []string{tc.value}, values)
		})
	}
}

func TestReviewF1DistinctMessageRecovery(t *testing.T) {
	first := responsesMessageOutput("first", "suppressed")[0]
	first.ID = "first_id"
	second := responsesMessageOutput("second")[0]
	second.ID = "second_id"
	got, state := reviewConvert(t, *responsesCreated(), reviewItem("added", 0, first),
		ResponsesStreamEvent{Type: "response.output_text.delta", Delta: "fir"}, reviewTerminal(first, second))
	require.NoError(t, state.Err)
	require.Equal(t, "firstsecond", collectAnthropicText(got))
}

func TestReviewF2OpenCallsCertified(t *testing.T) {
	for _, kind := range []string{"function_call_arguments", "custom_tool_call_input"} {
		t.Run(kind, func(t *testing.T) {
			call := ResponsesOutput{Type: "function_call", CallID: "call_a", Name: "Read"}
			if kind == "custom_tool_call_input" {
				call.Type = "custom_tool_call"
			}
			got, state := reviewConvert(t, *responsesCreated(), reviewItem("added", 0, call),
				ResponsesStreamEvent{Type: "response." + kind + ".done", Arguments: `{}`, Input: "raw"}, reviewTerminal())
			require.NoError(t, state.Err)
			kinds, values := bridgeBlockSequence(t, got)
			require.Equal(t, []string{"tool_use:Read"}, kinds)
			want := `{}`
			if call.Type == "custom_tool_call" {
				want = `{"input":"raw"}`
			}
			require.Equal(t, []string{want}, values)
		})
	}
}

func TestReviewF3ClosedMessageRecovery(t *testing.T) {
	message := ResponsesOutput{Type: "message", ID: "msg1"}
	answer := responsesMessageOutput("answer")[0]
	answer.ID = message.ID
	got, state := reviewConvert(t, *responsesCreated(), reviewItem("added", 0, message), reviewItem("done", 0, message), reviewTerminal(answer))
	require.NoError(t, state.Err)
	require.Equal(t, "answer", collectAnthropicText(got))
}

func TestReviewF4InProgressDone(t *testing.T) {
	call := ResponsesOutput{Type: "function_call", CallID: "call_a", Name: "Read", Arguments: `{"a":1}`, Status: "in_progress"}
	final := call
	final.Status, final.Arguments = "completed", ""
	got, state := reviewConvert(t, *responsesCreated(), reviewItem("done", 0, call), reviewTerminal(final))
	require.NoError(t, state.Err)
	_, values := bridgeBlockSequence(t, got)
	require.Equal(t, []string{`{"a":1}`}, values)
}

func TestReviewF5ItemIdentity(t *testing.T) {
	message := responsesMessageOutput("answer")[0]
	message.ID = "new"
	call := ResponsesOutput{Type: "function_call", ID: "new", Name: "Read", CallID: "call_a", Arguments: `{}`}
	for _, done := range []ResponsesOutput{message, {Type: "reasoning", ID: "new", EncryptedContent: "signature"}, call} {
		t.Run(done.Type, func(t *testing.T) {
			got, state := reviewConvert(t, *responsesCreated(), reviewItem("added", 0, ResponsesOutput{Type: done.Type, ID: "old"}), reviewItem("done", 0, done), reviewTerminal())
			require.NoError(t, state.Err)
			_, values := bridgeBlockSequence(t, got)
			require.Len(t, values, 1)
		})
	}
	t.Run("conflicting call ID", func(t *testing.T) {
		added := call
		added.CallID = "call_other"
		_, state := reviewConvert(t, *responsesCreated(), reviewItem("added", 0, added), reviewItem("done", 0, call), reviewTerminal())
		require.ErrorContains(t, state.Err, "call ID")
	})
}

func TestReviewF7OutputIndexReuse(t *testing.T) {
	call := ResponsesOutput{Type: "function_call", ID: "fc", Name: "Read", CallID: "call_a", Arguments: `{}`}
	first, last := responsesMessageOutput("first")[0], responsesMessageOutput("last")[0]
	first.ID, last.ID = "first_id", "last_id"
	got, state := reviewConvert(t, *responsesCreated(), reviewItem("added", 0, first),
		ResponsesStreamEvent{Type: "response.output_text.delta", Delta: "first"},
		reviewItem("added", 0, call), reviewItem("done", 0, call),
		reviewItem("added", 0, last), reviewItem("done", 0, last), reviewTerminal())
	require.NoError(t, state.Err)
	kinds, values := bridgeBlockSequence(t, got)
	require.Equal(t, []string{"text:", "tool_use:Read", "text:"}, kinds)
	require.Equal(t, []string{"first", `{}`, "last"}, values)
}

func TestReviewF8MissingCreated(t *testing.T) {
	got, state := reviewConvert(t, ResponsesStreamEvent{Type: "response.output_text.delta", Delta: "answer"}, *responsesCreated(), reviewTerminal())
	require.NoError(t, state.Err)
	require.Equal(t, "message_start", got[0].Type)
	starts := 0
	for _, event := range got {
		if event.Type == "message_start" {
			starts++
		}
	}
	require.Equal(t, 1, starts)
}

func TestReviewF11ReasoningParts(t *testing.T) {
	got, state := reviewConvert(t, *responsesCreated(),
		ResponsesStreamEvent{Type: "response.reasoning_text.done", Text: "raw"},
		ResponsesStreamEvent{Type: "response.reasoning_summary_text.delta", Delta: "summary"},
		reviewItem("done", 0, ResponsesOutput{Type: "reasoning",
			Content: []ResponsesContentPart{{Type: "reasoning_text", Text: "raw"}},
			Summary: []ResponsesSummary{{Type: "summary_text", Text: "summary"}},
		}), reviewTerminal())
	require.NoError(t, state.Err)
	_, values := bridgeBlockSequence(t, got)
	require.Equal(t, []string{"summary"}, values)
}

func TestReviewF6TruncatedArguments(t *testing.T) {
	for _, status := range []string{"incomplete", ""} {
		t.Run("item status="+status, func(t *testing.T) {
			call := ResponsesOutput{Type: "function_call", CallID: "call_a", Name: "Read", Status: status}
			terminal := ResponsesStreamEvent{Type: "response.incomplete", Response: &ResponsesResponse{
				Status: "incomplete", IncompleteDetails: &ResponsesIncompleteDetails{Reason: "max_output_tokens"},
				Usage: &ResponsesUsage{InputTokens: 7, OutputTokens: 9},
			}}
			got, state := reviewConvert(t, *responsesCreated(), reviewItem("added", 0, call),
				ResponsesStreamEvent{Type: "response.function_call_arguments.done", Arguments: `{"a":`}, reviewItem("done", 0, call), terminal)
			require.NoError(t, state.Err)
			require.Len(t, got, 3)
			require.Equal(t, "max_tokens", got[1].Delta.StopReason)
			require.Equal(t, 7, got[1].Usage.InputTokens)
			require.Equal(t, 9, got[1].Usage.OutputTokens)
		})
	}
}

func TestReviewF2OpenCallTerminalOutcomes(t *testing.T) {
	for _, terminalType := range []string{"response.completed", "response.incomplete", "response.failed", "response.cancelled", "EOF"} {
		t.Run(terminalType, func(t *testing.T) {
			call := ResponsesOutput{Type: "function_call", CallID: "call_a", Name: "Read"}
			got, state := bridgeConvert(t, *responsesCreated(), reviewItem("added", 0, call),
				ResponsesStreamEvent{Type: "response.function_call_arguments.delta", Delta: `{"a":`}, reviewItem("done", 0, call))
			require.NoError(t, state.Err)
			if terminalType == "EOF" {
				got = append(got, FinalizeResponsesAnthropicStream(state)...)
			} else {
				terminal := reviewTerminal()
				terminal.Type = terminalType
				got = append(got, ResponsesEventToAnthropicEvents(&terminal, state)...)
			}
			require.Zero(t, state.pendingBytes)
			if terminalType == "response.completed" {
				require.ErrorContains(t, state.Err, "invalid completed function call JSON object")
			} else {
				require.NoError(t, state.Err)
				kinds, _ := bridgeBlockSequence(t, got)
				require.Empty(t, kinds)
				require.True(t, state.MessageStopSent)
			}
		})
	}
}

func TestReviewF7ReuseRespectsItemLimit(t *testing.T) {
	state := NewResponsesEventToAnthropicState()
	for i := 0; i <= responsesItemLimit; i++ {
		kind := "message"
		if i%2 == 1 {
			kind = "reasoning"
		}
		added := reviewItem("added", 0, ResponsesOutput{Type: kind})
		ResponsesEventToAnthropicEvents(&added, state)
		if i < responsesItemLimit {
			require.NoError(t, state.Err)
		}
	}
	require.ErrorContains(t, state.Err, "output items")
	require.Zero(t, state.pendingBytes)
}

func TestReviewF11CombinedPartLimit(t *testing.T) {
	state := NewResponsesEventToAnthropicState()
	for i := 0; i < responsesPartLimit; i++ {
		ResponsesEventToAnthropicEvents(&ResponsesStreamEvent{Type: "response.reasoning_text.done", ContentIndex: i, Text: "raw"}, state)
	}
	require.NoError(t, state.Err)
	ResponsesEventToAnthropicEvents(&ResponsesStreamEvent{Type: "response.reasoning_summary_text.delta", Delta: "summary"}, state)
	require.ErrorContains(t, state.Err, "parts per item")
	require.Zero(t, state.pendingBytes)
}
