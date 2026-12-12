package apicompat

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func bridgeConvert(t *testing.T, events ...ResponsesStreamEvent) ([]AnthropicStreamEvent, *ResponsesEventToAnthropicState) {
	t.Helper()
	state := NewResponsesEventToAnthropicState()
	var got []AnthropicStreamEvent
	for i := range events {
		got = append(got, ResponsesEventToAnthropicEvents(&events[i], state)...)
	}
	return got, state
}

func bridgeBlockSequence(t *testing.T, events []AnthropicStreamEvent) ([]string, []string) {
	t.Helper()
	var kinds, values []string
	open := -1
	for _, evt := range events {
		switch evt.Type {
		case "content_block_start":
			if open != -1 || evt.Index == nil || *evt.Index != len(kinds) {
				t.Fatalf("invalid block start: open=%d expected=%d index=%v event=%+v", open, len(kinds), *evt.Index, evt)
			}
			open = *evt.Index
			kinds = append(kinds, evt.ContentBlock.Type+":"+evt.ContentBlock.Name)
			values = append(values, "")
		case "content_block_delta":
			if evt.Index == nil || *evt.Index != open {
				t.Fatalf("delta outside active block: open=%d event=%+v", open, evt)
			}
			if evt.Delta != nil {
				values[open] += evt.Delta.Text + evt.Delta.Thinking + evt.Delta.PartialJSON + evt.Delta.Signature
			}
		case "content_block_stop":
			if evt.Index == nil || *evt.Index != open {
				t.Fatalf("stop outside active block: open=%d event=%+v", open, evt)
			}
			open = -1
		}
	}
	if open != -1 {
		t.Fatalf("unclosed block %d", open)
	}
	return kinds, values
}

func TestBridgeStreamInterleavedToolsRemainInSourceOrder(t *testing.T) {
	got, state := bridgeConvert(t,
		ResponsesStreamEvent{Type: "response.created"},
		ResponsesStreamEvent{Type: "response.output_item.added", OutputIndex: 0, Item: &ResponsesOutput{Type: "function_call", Name: "Edit", CallID: "call_a"}},
		ResponsesStreamEvent{Type: "response.output_item.added", OutputIndex: 1, Item: &ResponsesOutput{Type: "function_call", Name: "PowerShell", CallID: "call_b"}},
		ResponsesStreamEvent{Type: "response.function_call_arguments.delta", OutputIndex: 1, Delta: `{"command":"pwd"}`},
		ResponsesStreamEvent{Type: "response.function_call_arguments.done", OutputIndex: 1, Arguments: `{"command":"pwd"}`},
		ResponsesStreamEvent{Type: "response.output_item.done", OutputIndex: 1, Item: &ResponsesOutput{Type: "function_call", Name: "PowerShell", CallID: "call_b", Arguments: `{"command":"pwd"}`}},
		ResponsesStreamEvent{Type: "response.function_call_arguments.delta", OutputIndex: 0, Delta: `{"file":"a"}`},
		ResponsesStreamEvent{Type: "response.function_call_arguments.done", OutputIndex: 0, Arguments: `{"file":"a"}`},
		ResponsesStreamEvent{Type: "response.output_item.done", OutputIndex: 0, Item: &ResponsesOutput{Type: "function_call", Name: "Edit", CallID: "call_a", Arguments: `{"file":"a"}`}},
		ResponsesStreamEvent{Type: "response.completed", Response: &ResponsesResponse{Status: "completed"}},
	)
	if state.Err != nil {
		t.Fatal(state.Err)
	}
	kinds, values := bridgeBlockSequence(t, got)
	if strings.Join(kinds, ",") != "tool_use:Edit,tool_use:PowerShell" || strings.Join(values, ",") != `{"file":"a"},{"command":"pwd"}` {
		t.Fatalf("source-order tool calls: kinds=%v values=%v", kinds, values)
	}
}

func TestBridgeStreamPartsSignatureAndTerminalDeduplication(t *testing.T) {
	got, state := bridgeConvert(t,
		ResponsesStreamEvent{Type: "response.created"},
		ResponsesStreamEvent{Type: "response.output_item.added", OutputIndex: 0, Item: &ResponsesOutput{Type: "reasoning"}},
		ResponsesStreamEvent{Type: "response.reasoning_summary_text.delta", OutputIndex: 0, SummaryIndex: 0, Delta: "first"},
		ResponsesStreamEvent{Type: "response.output_item.added", OutputIndex: 1, Item: &ResponsesOutput{Type: "message"}},
		ResponsesStreamEvent{Type: "response.output_text.delta", OutputIndex: 1, ContentIndex: 1, Delta: "later"},
		ResponsesStreamEvent{Type: "response.reasoning_summary_text.done", OutputIndex: 0, SummaryIndex: 0, Text: "first"},
		ResponsesStreamEvent{Type: "response.reasoning_summary_text.done", OutputIndex: 0, SummaryIndex: 1, Text: "second"},
		ResponsesStreamEvent{Type: "response.output_item.done", OutputIndex: 0, Item: &ResponsesOutput{Type: "reasoning", EncryptedContent: "sig", Summary: []ResponsesSummary{{Type: "summary_text", Text: "first"}, {Type: "summary_text", Text: "second"}}}},
		ResponsesStreamEvent{Type: "response.output_text.done", OutputIndex: 1, ContentIndex: 0, Text: "before"},
		ResponsesStreamEvent{Type: "response.output_text.done", OutputIndex: 1, ContentIndex: 1, Text: "later"},
		ResponsesStreamEvent{Type: "response.output_item.done", OutputIndex: 1, Item: &ResponsesOutput{Type: "message", Content: []ResponsesContentPart{{Type: "output_text", Text: "before"}, {Type: "output_text", Text: "later"}}}},
		ResponsesStreamEvent{Type: "response.completed", Response: &ResponsesResponse{Status: "completed", Output: []ResponsesOutput{{Type: "reasoning", EncryptedContent: "sig", Summary: []ResponsesSummary{{Type: "summary_text", Text: "first"}, {Type: "summary_text", Text: "second"}}}, {Type: "message", Content: []ResponsesContentPart{{Type: "output_text", Text: "before"}, {Type: "output_text", Text: "later"}}}}}},
	)
	if state.Err != nil {
		t.Fatal(state.Err)
	}
	kinds, values := bridgeBlockSequence(t, got)
	if strings.Join(kinds, ",") != "thinking:,text:,text:" || strings.Join(values, ",") != "firstsecondsig,before,later" {
		t.Fatalf("parts/signature: kinds=%v values=%v", kinds, values)
	}
}

func TestBridgeStreamNeverEmitsUnfinishedOrInvalidCalls(t *testing.T) {
	for _, terminal := range []string{"response.failed", "response.incomplete", "EOF"} {
		t.Run(terminal, func(t *testing.T) {
			events := []ResponsesStreamEvent{
				{Type: "response.created"},
				{Type: "response.output_item.added", Item: &ResponsesOutput{Type: "function_call", Name: "Edit", CallID: "call_a"}},
				{Type: "response.function_call_arguments.delta", Delta: `{"file":`},
			}
			got, state := bridgeConvert(t, events...)
			if terminal == "EOF" {
				got = append(got, FinalizeResponsesAnthropicStream(state)...)
			} else {
				got = append(got, ResponsesEventToAnthropicEvents(&ResponsesStreamEvent{Type: terminal, Response: &ResponsesResponse{Status: strings.TrimPrefix(terminal, "response.")}}, state)...)
			}
			for _, evt := range got {
				if evt.ContentBlock != nil && evt.ContentBlock.Type == "tool_use" {
					t.Fatalf("unfinished tool emitted: %+v", got)
				}
			}
		})
	}
	for _, status := range []string{"completed", "incomplete"} {
		t.Run("invalid arguments, item "+status, func(t *testing.T) {
			call := ResponsesOutput{Type: "function_call", Name: "Edit", CallID: "call_a", Status: status}
			got, state := bridgeConvert(t,
				reviewItem("added", 0, call),
				ResponsesStreamEvent{Type: "response.function_call_arguments.done", Arguments: `{"file":`},
			)
			require.NoError(t, state.Err)
			require.Empty(t, got)
			got = ResponsesEventToAnthropicEvents(&ResponsesStreamEvent{Type: "response.output_item.done", Item: &call}, state)
			require.Empty(t, got)
			if status == "completed" {
				require.ErrorContains(t, state.Err, "invalid completed function call JSON object")
				err := state.Err
				terminal := reviewTerminal()
				require.Empty(t, ResponsesEventToAnthropicEvents(&terminal, state))
				require.Same(t, err, state.Err)
			} else {
				got = ResponsesEventToAnthropicEvents(&ResponsesStreamEvent{Type: "response.incomplete", Response: &ResponsesResponse{
					Status: "incomplete", IncompleteDetails: &ResponsesIncompleteDetails{Reason: "max_output_tokens"},
				}}, state)
				require.NoError(t, state.Err)
				kinds, _ := bridgeBlockSequence(t, got)
				require.Empty(t, kinds)
				require.Len(t, got, 3)
				require.Equal(t, "max_tokens", got[1].Delta.StopReason)
			}
			require.Zero(t, state.pendingBytes)
		})
	}
}

func TestBridgeStreamCustomInputDeltaAndDone(t *testing.T) {
	got, state := bridgeConvert(t,
		ResponsesStreamEvent{Type: "response.output_item.added", Item: &ResponsesOutput{Type: "custom_tool_call", Name: "apply_patch", CallID: "call_patch"}},
		ResponsesStreamEvent{Type: "response.custom_tool_call_input.delta", Delta: "one"},
		ResponsesStreamEvent{Type: "response.custom_tool_call_input.delta", Delta: "two"},
		ResponsesStreamEvent{Type: "response.custom_tool_call_input.done", Input: "onetwo"},
		ResponsesStreamEvent{Type: "response.output_item.done", Item: &ResponsesOutput{Type: "custom_tool_call", Name: "apply_patch", CallID: "call_patch", Input: "onetwo"}},
	)
	requireBridgeCustomTool(t, got, state, "call_patch", "onetwo")
}

func TestBridgeStreamTerminalOnlyCustomWrapsInput(t *testing.T) {
	got, state := bridgeConvert(t, ResponsesStreamEvent{Type: "response.completed", Response: &ResponsesResponse{Status: "completed", Output: []ResponsesOutput{
		{Type: "custom_tool_call", Name: "apply_patch", CallID: "call_custom", Input: "raw patch"},
	}, Usage: &ResponsesUsage{InputTokens: 12, OutputTokens: 3}}})
	requireBridgeCustomTool(t, got, state, "call_custom", "raw patch")
	if state.InputTokens != 12 || state.OutputTokens != 3 {
		t.Fatalf("custom input lost observed usage: %+v", state)
	}
}

func TestBridgeStreamTerminalOnlyWebSearch(t *testing.T) {
	got, state := bridgeConvert(t,
		ResponsesStreamEvent{Type: "response.created"},
		ResponsesStreamEvent{Type: "response.completed", Response: &ResponsesResponse{Status: "completed", Output: []ResponsesOutput{
			{Type: "message", Content: []ResponsesContentPart{{Type: "output_text", Text: "hello"}}},
			{Type: "web_search_call", ID: "search_1", Status: "completed", Action: &WebSearchAction{Query: "q"}},
		}, Usage: &ResponsesUsage{InputTokens: 12, OutputTokens: 3}}},
		ResponsesStreamEvent{Type: "response.done", Response: &ResponsesResponse{Status: "completed"}},
	)
	if state.Err != nil {
		t.Fatal(state.Err)
	}
	kinds, values := bridgeBlockSequence(t, got)
	if strings.Join(kinds, ",") != "text:,server_tool_use:web_search,web_search_tool_result:" || values[0] != "hello" {
		t.Fatalf("terminal content: kinds=%v values=%v", kinds, values)
	}
	var stops int
	for _, evt := range got {
		if evt.Type == "message_stop" {
			stops++
		}
	}
	if stops != 1 || state.InputTokens != 12 || state.OutputTokens != 3 {
		t.Fatalf("duplicate terminal/usage: stops=%d state=%+v", stops, state)
	}
}

func TestBridgeStreamLimitsAndObservedUsage(t *testing.T) {
	for _, tc := range []struct {
		name  string
		event ResponsesStreamEvent
	}{
		{"output_index", ResponsesStreamEvent{Type: "response.output_item.added", OutputIndex: 1024, Item: &ResponsesOutput{Type: "message"}}},
		{"part_index", ResponsesStreamEvent{Type: "response.output_text.delta", ContentIndex: 1024, Delta: "x"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := NewResponsesEventToAnthropicState()
			ResponsesEventToAnthropicEvents(&tc.event, state)
			if state.Err == nil {
				t.Fatalf("expected %s limit error", tc.name)
			}
			if events := FinalizeResponsesAnthropicStream(state); len(events) != 0 {
				t.Fatalf("failed conversion finalized: %+v", events)
			}
		})
	}
	state := NewResponsesEventToAnthropicState()
	ResponsesEventToAnthropicEvents(&ResponsesStreamEvent{Type: "response.created"}, state)
	ResponsesEventToAnthropicEvents(&ResponsesStreamEvent{Type: "response.output_item.added", Item: &ResponsesOutput{Type: "function_call", Name: "Edit"}}, state)
	ResponsesEventToAnthropicEvents(&ResponsesStreamEvent{Type: "response.completed", Usage: &ResponsesUsage{InputTokens: 42}, Response: &ResponsesResponse{Status: "completed", Output: []ResponsesOutput{{Type: "function_call", Arguments: `{"a":`}}}}, state)
	if state.Err == nil || state.InputTokens != 42 {
		t.Fatalf("complete invalid tool JSON should retain observed usage: err=%v input=%d", state.Err, state.InputTokens)
	}
}

func TestBridgeStreamLateDoneDoesNotReopenClosedItem(t *testing.T) {
	got, state := bridgeConvert(t,
		ResponsesStreamEvent{Type: "response.created"},
		ResponsesStreamEvent{Type: "response.output_item.added", Item: &ResponsesOutput{Type: "message"}},
		ResponsesStreamEvent{Type: "response.output_text.done", Text: "one"},
		ResponsesStreamEvent{Type: "response.output_item.done", Item: &ResponsesOutput{Type: "message", Content: []ResponsesContentPart{{Type: "output_text", Text: "one"}}}},
		ResponsesStreamEvent{Type: "response.output_item.added", OutputIndex: 1, Item: &ResponsesOutput{Type: "message", ID: "second"}},
		ResponsesStreamEvent{Type: "response.output_text.delta", OutputIndex: 0, Delta: "late"},
		ResponsesStreamEvent{Type: "response.output_text.done", OutputIndex: 1, Text: "two"},
		ResponsesStreamEvent{Type: "response.output_item.done", OutputIndex: 1, Item: &ResponsesOutput{Type: "message", Content: []ResponsesContentPart{{Type: "output_text", Text: "two"}}}},
	)
	if state.Err != nil {
		t.Fatal(state.Err)
	}
	kinds, values := bridgeBlockSequence(t, got)
	if strings.Join(kinds, ",") != "text:,text:" || strings.Join(values, ",") != "one,two" {
		t.Fatalf("late delta reopened closed block: kinds=%v values=%v", kinds, values)
	}
}

func TestBridgeStreamTerminalItemLeavesUndeliveredTextPartAlone(t *testing.T) {
	got, state := bridgeConvert(t,
		ResponsesStreamEvent{Type: "response.created"},
		ResponsesStreamEvent{Type: "response.output_item.added", Item: &ResponsesOutput{Type: "message"}},
		ResponsesStreamEvent{Type: "response.output_text.delta", ContentIndex: 0, Delta: "first"},
		ResponsesStreamEvent{Type: "response.completed", Response: &ResponsesResponse{Status: "completed", Output: []ResponsesOutput{{Type: "message", Content: []ResponsesContentPart{{Type: "output_text", Text: "first"}, {Type: "output_text", Text: "second"}}}}}},
	)
	if state.Err != nil {
		t.Fatal(state.Err)
	}
	kinds, values := bridgeBlockSequence(t, got)
	if strings.Join(kinds, ",") != "text:" || strings.Join(values, ",") != "first" {
		t.Fatalf("missing terminal part: kinds=%v values=%v", kinds, values)
	}
}

func TestBridgeStreamReversedToolCompletionDoesNotOvertakeText(t *testing.T) {
	state := NewResponsesEventToAnthropicState()
	var got []AnthropicStreamEvent
	for _, event := range []ResponsesStreamEvent{
		{Type: "response.created"},
		{Type: "response.output_item.added", Item: &ResponsesOutput{Type: "message"}},
		{Type: "response.output_text.delta", Delta: "hello "},
		{Type: "response.output_item.added", OutputIndex: 1, Item: &ResponsesOutput{Type: "function_call", Name: "Edit", CallID: "call_a"}},
		{Type: "response.function_call_arguments.done", OutputIndex: 1, Arguments: `{}`},
		{Type: "response.output_item.done", OutputIndex: 1, Item: &ResponsesOutput{Type: "function_call", Arguments: `{}`}},
	} {
		got = append(got, ResponsesEventToAnthropicEvents(&event, state)...)
	}
	for _, evt := range got {
		if evt.ContentBlock != nil && evt.ContentBlock.Type == "tool_use" {
			t.Fatal("later complete tool overtook active text")
		}
	}
	for _, event := range []ResponsesStreamEvent{
		{Type: "response.output_text.done", Text: "hello world"},
		{Type: "response.output_item.done", Item: &ResponsesOutput{Type: "message", Content: []ResponsesContentPart{{Type: "output_text", Text: "hello world"}}}},
		{Type: "response.completed", Response: &ResponsesResponse{Status: "completed"}},
	} {
		got = append(got, ResponsesEventToAnthropicEvents(&event, state)...)
	}
	if state.Err != nil {
		t.Fatal(state.Err)
	}
	kinds, values := bridgeBlockSequence(t, got)
	if strings.Join(kinds, ",") != "text:,tool_use:Edit" || strings.Join(values, ",") != "hello world,{}" {
		t.Fatalf("interleaved text/tool: kinds=%v values=%v", kinds, values)
	}
}

func TestBridgeStreamPendingLimitAndReadSanitization(t *testing.T) {
	_, state := bridgeConvert(t,
		ResponsesStreamEvent{Type: "response.output_item.added", Item: &ResponsesOutput{Type: "reasoning"}},
		ResponsesStreamEvent{Type: "response.output_item.added", OutputIndex: 1, Item: &ResponsesOutput{Type: "function_call", Name: "Edit", CallID: "call_a"}},
		ResponsesStreamEvent{Type: "response.function_call_arguments.delta", OutputIndex: 1, Delta: strings.Repeat("界", 3*1024*1024)},
	)
	if state.Err == nil {
		t.Fatal("buffer over 8MiB must fail")
	}
	if more := ResponsesEventToAnthropicEvents(&ResponsesStreamEvent{Type: "response.output_item.done", OutputIndex: 1, Item: &ResponsesOutput{Type: "function_call", Arguments: `{}`}}, state); len(more) != 0 {
		t.Fatalf("failed stream emitted tool: %+v", more)
	}
	got, state := bridgeConvert(t,
		ResponsesStreamEvent{Type: "response.output_item.added", Item: &ResponsesOutput{Type: "function_call", Name: "Read", CallID: "call_a"}},
		ResponsesStreamEvent{Type: "response.function_call_arguments.done", Arguments: `{"file_path":"a","pages":""}`},
		ResponsesStreamEvent{Type: "response.output_item.done", Item: &ResponsesOutput{Type: "function_call", Name: "Read", CallID: "call_a", Arguments: `{"file_path":"a","pages":""}`}},
	)
	if state.Err != nil {
		t.Fatal(state.Err)
	}
	_, values := bridgeBlockSequence(t, got)
	if len(values) != 1 || !json.Valid([]byte(values[0])) || strings.Contains(values[0], `"pages"`) {
		t.Fatalf("Read sanitation: %v", values)
	}
}

func requireBridgeCustomTool(t *testing.T, events []AnthropicStreamEvent, state *ResponsesEventToAnthropicState, id, input string) {
	t.Helper()
	want, err := json.Marshal(map[string]string{"input": input})
	require.NoError(t, err)
	require.NoError(t, state.Err)
	kinds, values := bridgeBlockSequence(t, events)
	require.Equal(t, []string{"tool_use:apply_patch"}, kinds)
	require.Equal(t, []string{string(want)}, values)
	for _, evt := range events {
		if evt.Type == "content_block_start" {
			require.Equal(t, id, evt.ContentBlock.ID)
		}
	}
}
