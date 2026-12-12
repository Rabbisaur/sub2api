package apicompat

import "strings"

// Responses assistant message phases.
const (
	ResponsesPhaseCommentary  = "commentary"
	ResponsesPhaseFinalAnswer = "final_answer"
)

// ResponsesPhaseAgreement counts how often an upstream-reported phase matches
// the phase the bridge would derive for the same response.
type ResponsesPhaseAgreement struct {
	Observed int
	Agree    int
	Disagree int
}

// ClassifyResponsesPhase compares an upstream phase with the bridge rule:
// commentary is expected alongside a function_call, final_answer without one.
// observed is false when phase is not a known value.
func ClassifyResponsesPhase(phase string, hasFunctionCall bool) (agree, observed bool) {
	switch phase {
	case ResponsesPhaseCommentary:
		return hasFunctionCall, true
	case ResponsesPhaseFinalAnswer:
		return !hasFunctionCall, true
	}
	return false, false
}

func (a *ResponsesPhaseAgreement) add(phase string, hasFunctionCall bool) {
	agree, observed := ClassifyResponsesPhase(phase, hasFunctionCall)
	if !observed {
		return
	}
	a.Observed++
	if agree {
		a.Agree++
	} else {
		a.Disagree++
	}
}

func isResponsesToolCallType(t string) bool {
	return t == "function_call" || t == "custom_tool_call"
}

// ResponsesPhaseAgreementOf summarises phase agreement for a complete response.
func ResponsesPhaseAgreementOf(resp *ResponsesResponse) ResponsesPhaseAgreement {
	var out ResponsesPhaseAgreement
	if resp == nil {
		return out
	}
	hasFunctionCall := false
	for i := range resp.Output {
		if isResponsesToolCallType(resp.Output[i].Type) {
			hasFunctionCall = true
			break
		}
	}
	for i := range resp.Output {
		if resp.Output[i].Type == "message" {
			out.add(resp.Output[i].Phase, hasFunctionCall)
		}
	}
	return out
}

// resToAnthObservePhase records upstream phases and tool calls from a stream
// event. It only reads the event and never influences conversion.
func resToAnthObservePhase(state *ResponsesEventToAnthropicState, evt *ResponsesStreamEvent) {
	if strings.HasPrefix(evt.Type, "response.function_call_arguments") ||
		strings.HasPrefix(evt.Type, "response.custom_tool_call_input") {
		state.sawFunctionCall = true
	}
	observe := func(index int, item *ResponsesOutput) {
		if isResponsesToolCallType(item.Type) {
			state.sawFunctionCall = true
		}
		if item.Type != "message" || item.Phase == "" || index < 0 || index >= responsesItemLimit {
			return
		}
		if state.phases == nil {
			state.phases = make(map[int]string)
		}
		state.phases[index] = item.Phase
	}
	if evt.Item != nil {
		observe(evt.OutputIndex, evt.Item)
	}
	if evt.Response != nil {
		for i := range evt.Response.Output {
			observe(i, &evt.Response.Output[i])
		}
	}
}

// PhaseAgreement summarises phase agreement for the items seen on this stream.
// Call it after the stream has finished.
func (s *ResponsesEventToAnthropicState) PhaseAgreement() ResponsesPhaseAgreement {
	var out ResponsesPhaseAgreement
	for _, phase := range s.phases {
		out.add(phase, s.sawFunctionCall)
	}
	return out
}
