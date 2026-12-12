package apicompat

import (
	"encoding/json"
	"strings"
	"testing"
)

func phasePolicy() ResponsesReplayPolicy {
	return ResponsesReplayPolicy{AllowGPTReasoning: true, EmitAssistantPhase: true}
}

// phasesOf returns "type:phase" per item so a test can assert ordering and
// that only message items are labelled.
func phasesOf(items []ResponsesInputItem) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.Type+":"+it.Phase)
	}
	return out
}

func requirePhases(t *testing.T, items []ResponsesInputItem, want ...string) {
	t.Helper()
	got := phasesOf(items)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("phases = %v; want %v", got, want)
	}
}

func TestPhase_CommentaryWhenMessageHasToolUse(t *testing.T) {
	items, _ := bridgeRequestItems(t, `[{"type":"text","text":"let me look"},{"type":"tool_use","id":"call_A","name":"Read","input":{"file_path":"/a"}}]`, phasePolicy())
	requirePhases(t, items, "message:commentary", "function_call:")
}

func TestPhase_FinalAnswerLastTextNoTools(t *testing.T) {
	items, _ := bridgeRequestItems(t, `[{"type":"thinking","thinking":"hm","signature":"gAAAA-one"},{"type":"text","text":"done"}]`, phasePolicy())
	requirePhases(t, items, "reasoning:", "message:final_answer")
}

func TestPhase_EarlierSegmentsCommentary(t *testing.T) {
	items, _ := bridgeRequestItems(t, `[{"type":"text","text":"A"},{"type":"thinking","signature":"gAAAA-one"},{"type":"text","text":"B"}]`, phasePolicy())
	requirePhases(t, items, "message:commentary", "reasoning:", "message:final_answer")
}

func TestPhase_ToolUseMakesEveryTextCommentary(t *testing.T) {
	items, _ := bridgeRequestItems(t, `[{"type":"text","text":"A"},{"type":"tool_use","id":"call_A","name":"Read","input":{}},{"type":"text","text":"B"}]`, phasePolicy())
	requirePhases(t, items, "message:commentary", "function_call:", "message:commentary")
}

func TestPhase_ZeroPolicyByteIdentical(t *testing.T) {
	for _, policy := range []ResponsesReplayPolicy{{}, {AllowGPTReasoning: true}} {
		_, wire := bridgeRequestItems(t, `[{"type":"text","text":"A"},{"type":"tool_use","id":"call_A","name":"Read","input":{}},{"type":"text","text":"B"}]`, policy)
		raw, err := json.Marshal(wire)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), `"phase"`) {
			t.Fatalf("zero-value phase policy emitted a phase key: %s", raw)
		}
	}
	// Plain-string assistant content and the zero struct values too.
	raw, _ := json.Marshal(ResponsesInputItem{Type: "message", Role: "assistant"})
	if strings.Contains(string(raw), "phase") {
		t.Fatalf("zero ResponsesInputItem has phase key: %s", raw)
	}
	raw, _ = json.Marshal(ResponsesOutput{Type: "message"})
	if strings.Contains(string(raw), "phase") {
		t.Fatalf("zero ResponsesOutput has phase key: %s", raw)
	}
}

func TestPhase_OutputItemParsesUpstreamPhase(t *testing.T) {
	var out ResponsesOutput
	if err := json.Unmarshal([]byte(`{"type":"message","role":"assistant","phase":"commentary"}`), &out); err != nil {
		t.Fatal(err)
	}
	if out.Phase != "commentary" {
		t.Fatalf("Phase = %q", out.Phase)
	}
}

func TestPhaseAgreementCommentaryWithFunctionCallAgrees(t *testing.T) {
	agree, observed := ClassifyResponsesPhase("commentary", true)
	if !observed || !agree {
		t.Fatalf("agree=%v observed=%v", agree, observed)
	}
}

func TestPhaseAgreementFinalAnswerAloneAgrees(t *testing.T) {
	agree, observed := ClassifyResponsesPhase("final_answer", false)
	if !observed || !agree {
		t.Fatalf("agree=%v observed=%v", agree, observed)
	}
}

func TestPhaseAgreementCommentaryWithoutToolsDisagrees(t *testing.T) {
	agree, observed := ClassifyResponsesPhase("commentary", false)
	if !observed || agree {
		t.Fatalf("agree=%v observed=%v", agree, observed)
	}
	agree, observed = ClassifyResponsesPhase("final_answer", true)
	if !observed || agree {
		t.Fatalf("final_answer+tool: agree=%v observed=%v", agree, observed)
	}
}

func TestPhaseAgreementUnknownOrEmptyIsNotObserved(t *testing.T) {
	for _, p := range []string{"", "other"} {
		if _, observed := ClassifyResponsesPhase(p, true); observed {
			t.Fatalf("phase %q observed", p)
		}
	}
}

func TestPhaseAgreementNonStreamingResponse(t *testing.T) {
	resp := &ResponsesResponse{Output: []ResponsesOutput{
		{Type: "message", Phase: "commentary"},
		{Type: "function_call", CallID: "c1", Name: "Read"},
		{Type: "message"}, // no phase: not observed
	}}
	got := ResponsesPhaseAgreementOf(resp)
	if got != (ResponsesPhaseAgreement{Observed: 1, Agree: 1}) {
		t.Fatalf("got %+v", got)
	}
	resp = &ResponsesResponse{Output: []ResponsesOutput{{Type: "message", Phase: "commentary"}}}
	if got := ResponsesPhaseAgreementOf(resp); got != (ResponsesPhaseAgreement{Observed: 1, Disagree: 1}) {
		t.Fatalf("got %+v", got)
	}
	if got := ResponsesPhaseAgreementOf(nil); got != (ResponsesPhaseAgreement{}) {
		t.Fatalf("nil response: %+v", got)
	}
}

func TestPhaseAgreementStreamState(t *testing.T) {
	state := NewResponsesEventToAnthropicState()
	feed := func(evt ResponsesStreamEvent) { ResponsesEventToAnthropicEvents(&evt, state) }
	feed(ResponsesStreamEvent{Type: "response.created", Response: &ResponsesResponse{ID: "r", Model: "gpt-5.5"}})
	feed(ResponsesStreamEvent{Type: "response.output_item.added", OutputIndex: 0, Item: &ResponsesOutput{Type: "message", Role: "assistant", Phase: "commentary"}})
	feed(ResponsesStreamEvent{Type: "response.output_text.delta", OutputIndex: 0, Delta: "looking"})
	feed(ResponsesStreamEvent{Type: "response.output_item.added", OutputIndex: 1, Item: &ResponsesOutput{Type: "function_call", CallID: "c1", Name: "Read"}})
	feed(ResponsesStreamEvent{Type: "response.output_item.done", OutputIndex: 1, Item: &ResponsesOutput{Type: "function_call", CallID: "c1", Name: "Read", Arguments: "{}", Status: "completed"}})
	FinalizeResponsesAnthropicStream(state)
	if got := state.PhaseAgreement(); got != (ResponsesPhaseAgreement{Observed: 1, Agree: 1}) {
		t.Fatalf("got %+v", got)
	}
}
