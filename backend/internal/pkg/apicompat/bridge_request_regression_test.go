package apicompat

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

func bridgeRequestItems(t *testing.T, content string, policy ResponsesReplayPolicy) ([]ResponsesInputItem, []map[string]json.RawMessage) {
	t.Helper()
	req := &AnthropicRequest{
		Model:    "gpt-5.2",
		Messages: []AnthropicMessage{{Role: "assistant", Content: json.RawMessage(content)}},
	}
	converted, err := AnthropicToResponsesWithOptions(req, AnthropicToResponsesOptions{ReplayPolicy: policy})
	if err != nil {
		t.Fatal(err)
	}
	var items []ResponsesInputItem
	if err := json.Unmarshal(converted.Input, &items); err != nil {
		t.Fatal(err)
	}
	var wire []map[string]json.RawMessage
	if err := json.Unmarshal(converted.Input, &wire); err != nil {
		t.Fatal(err)
	}
	return items, wire
}

func TestBridgeRequestGPTReasoningReplayOrderAndSummary(t *testing.T) {
	items, wire := bridgeRequestItems(t, `[{"type":"text","text":"first"},{"type":"thinking","thinking":"visible","signature":"gAAAA-one "},{"type":"tool_use","id":"call_A","name":"Read","input":{"file_path":"/a"}},{"type":"text","text":"after tool"},{"type":"thinking","signature":"gAAAA-two"},{"type":"text","text":"last"}]`, ResponsesReplayPolicy{AllowGPTReasoning: true})
	wantTypes := []string{"message", "reasoning", "function_call", "message", "reasoning", "message"}
	if len(items) != len(wantTypes) {
		t.Fatalf("items = %+v; want types %v", items, wantTypes)
	}
	for i, typ := range wantTypes {
		if items[i].Type != typ {
			t.Errorf("item %d type = %q; want %q", i, items[i].Type, typ)
		}
	}
	if items[1].EncryptedContent != "gAAAA-one " || items[4].EncryptedContent != "gAAAA-two" {
		t.Errorf("ciphertexts changed: %q, %q", items[1].EncryptedContent, items[4].EncryptedContent)
	}
	if got := string(wire[1]["summary"]); got != `[{"type":"summary_text","text":"visible"}]` {
		t.Errorf("reasoning summary = %s", got)
	}
	if got := string(wire[4]["summary"]); got != `[]` {
		t.Errorf("signature-only reasoning summary = %s; want []", got)
	}
	for i, item := range wire {
		if i != 1 && i != 4 && item["summary"] != nil {
			t.Errorf("non-reasoning item %d has summary: %s", i, item["summary"])
		}
	}
	for _, i := range []int{0, 3, 5} {
		var parts []ResponsesContentPart
		if err := json.Unmarshal(items[i].Content, &parts); err != nil || len(parts) != 1 {
			t.Fatalf("message %d parts = %+v, err %v", i, parts, err)
		}
	}
	if items[2].CallID != "call_A" || items[2].Name != "Read" || items[2].Arguments != `{"file_path":"/a"}` {
		t.Errorf("tool call changed: %+v", items[2])
	}
}

func TestBridgeRequestAdjacentTextAndTrailingReasoning(t *testing.T) {
	items, _ := bridgeRequestItems(t, `[{"type":"text","text":"one"},{"type":"text","text":"two"},{"type":"thinking","thinking":"end","signature":"gAAAA-last"}]`, ResponsesReplayPolicy{AllowGPTReasoning: true})
	if len(items) != 2 || items[0].Type != "message" || items[1].Type != "reasoning" {
		t.Fatalf("trailing reasoning order: %+v", items)
	}
	var parts []ResponsesContentPart
	if err := json.Unmarshal(items[0].Content, &parts); err != nil || len(parts) != 1 || parts[0].Text != "one\n\ntwo" {
		t.Fatalf("adjacent text parts = %+v, err %v", parts, err)
	}
	items, _ = bridgeRequestItems(t, `[{"type":"thinking","signature":"gAAAA-only"},{"type":"tool_use","id":"call_B","name":"Bash","input":{}}]`, ResponsesReplayPolicy{AllowGPTReasoning: true})
	if len(items) != 2 || items[0].Type != "reasoning" || items[1].Type != "function_call" {
		t.Fatalf("reasoning followed only by tool: %+v", items)
	}
}

func TestBridgeRequestReplayPolicyAndUnsafeSignatures(t *testing.T) {
	cases := []struct {
		name   string
		sig    string
		policy ResponsesReplayPolicy
		want   bool
	}{
		{"default GPT drop", "gAAAA-old", ResponsesReplayPolicy{}, false},
		{"default CC Switch envelope drop", " ccswitch-openai-reasoning-v1:wrapped ", ResponsesReplayPolicy{}, false},
		{"explicit CC Switch envelope drop", "ccswitch-openai-reasoning-v1:wrapped", ResponsesReplayPolicy{AllowGPTReasoning: true}, false},
		{"default padded GPT drop", " gAAAA-old ", ResponsesReplayPolicy{}, false},
		{"explicit padded GPT drop", " gAAAA-old ", ResponsesReplayPolicy{AllowGPTReasoning: true}, false},
		{"default legacy opaque", "legacy-opaque", ResponsesReplayPolicy{}, true},
		{"default legacy trim retained", " legacy-opaque ", ResponsesReplayPolicy{}, true},
		{"explicit GPT", "gAAAA-old", ResponsesReplayPolicy{AllowGPTReasoning: true}, true},
		{"explicit foreign opaque drop", "legacy-opaque", ResponsesReplayPolicy{AllowGPTReasoning: true}, false},
		{"empty signature", "", ResponsesReplayPolicy{AllowGPTReasoning: true}, false},
		{"whitespace signature", " \t ", ResponsesReplayPolicy{AllowGPTReasoning: true}, false},
		{"control signature", "gAAAA-\u0001", ResponsesReplayPolicy{AllowGPTReasoning: true}, false},
		{"oversized signature", "gAAAA" + strings.Repeat("x", 1<<20), ResponsesReplayPolicy{AllowGPTReasoning: true}, false},
		{"maximum signature", "gAAAA" + strings.Repeat("x", (1<<20)-5), ResponsesReplayPolicy{AllowGPTReasoning: true}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			content, err := json.Marshal([]AnthropicContentBlock{{Type: "thinking", Thinking: "visible", Signature: tc.sig}})
			if err != nil {
				t.Fatal(err)
			}
			items, _ := bridgeRequestItems(t, string(content), tc.policy)
			if (len(items) == 1 && items[0].Type == "reasoning") != tc.want {
				t.Fatalf("items = %+v; want reasoning %t", items, tc.want)
			}
			wantSig := tc.sig
			if !tc.policy.AllowGPTReasoning {
				wantSig = strings.TrimSpace(wantSig)
			}
			if tc.want && items[0].EncryptedContent != wantSig {
				t.Errorf("signature = %q; want %q", items[0].EncryptedContent, wantSig)
			}
		})
	}
}

func TestBridgeRequestDefaultOpaqueReasoningWireUnchanged(t *testing.T) {
	_, wire := bridgeRequestItems(t, `[{"type":"thinking","thinking":"visible","signature":" legacy-opaque "}]`, ResponsesReplayPolicy{})
	if len(wire) != 1 {
		t.Fatalf("items = %+v; want one legacy reasoning item", wire)
	}
	if got := string(wire[0]["encrypted_content"]); got != `"legacy-opaque"` {
		t.Errorf("legacy encrypted content = %s", got)
	}
	if _, ok := wire[0]["summary"]; ok {
		t.Errorf("legacy reasoning unexpectedly gained summary: %s", wire[0]["summary"])
	}
}

func TestBridgeRequestDefaultWrapperRetainsGPTDrop(t *testing.T) {
	req := &AnthropicRequest{Model: "gpt-5.2", Messages: []AnthropicMessage{{Role: "assistant", Content: json.RawMessage(`[{"type":"thinking","signature":"gAAAA-drop"}]`)}}}
	converted, err := AnthropicToResponses(req)
	if err != nil {
		t.Fatal(err)
	}
	if string(converted.Input) != "null" {
		t.Fatalf("default wrapper empty assistant input = %s; want null", converted.Input)
	}
}

func TestBridgeRequestReasoningWithoutSignatureDoesNotInventItems(t *testing.T) {
	items, _ := bridgeRequestItems(t, `[{"type":"thinking","thinking":"compacted away"},{"type":"tool_use","id":"call_1","name":"Read","input":{}}]`, ResponsesReplayPolicy{AllowGPTReasoning: true})
	if len(items) != 1 || items[0].Type != "function_call" {
		t.Fatalf("unsigned thinking became an item: %+v", items)
	}
	items, _ = bridgeRequestItems(t, `[{"type":"thinking","thinking":"compacted away"}]`, ResponsesReplayPolicy{AllowGPTReasoning: true})
	if len(items) != 0 {
		t.Fatalf("unsigned thinking became an item: %+v", items)
	}
}

func TestBridgeRequestToolResultErrorAndReferences(t *testing.T) {
	cases := []struct {
		name       string
		content    string
		isError    bool
		wantOutput string
		wantImage  bool
	}{
		{"error string", `"failure"`, true, "[tool_error]\nfailure", false},
		{"success unchanged", `"success"`, false, "success", false},
		{"empty error", `""`, true, "[tool_error]\n(empty)", false},
		{"image only error", `[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AA=="}}]`, true, "[tool_error]\n(empty)", true},
		{"mixed references", `[{"type":"text","text":"before"},{"type":"tool_reference","tool_name":"Edit\"\nnext"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AA=="}},{"type":"text","text":"after"}]`, true, "[tool_error]\nbefore\n\ntool_reference: \"Edit\\\"\\nnext\"\n\nafter", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			block := AnthropicContentBlock{Type: "tool_result", ToolUseID: "call_1", Content: json.RawMessage(tc.content), IsError: tc.isError}
			content, err := json.Marshal([]AnthropicContentBlock{block})
			if err != nil {
				t.Fatal(err)
			}
			req := &AnthropicRequest{Model: "gpt-5.2", Messages: []AnthropicMessage{{Role: "user", Content: content}}}
			converted, err := AnthropicToResponses(req)
			if err != nil {
				t.Fatal(err)
			}
			var items []ResponsesInputItem
			if err := json.Unmarshal(converted.Input, &items); err != nil {
				t.Fatal(err)
			}
			if len(items) < 1 || items[0].Type != "function_call_output" || items[0].CallID != "call_1" || items[0].Output != tc.wantOutput {
				t.Fatalf("tool result items = %+v; want output %q", items, tc.wantOutput)
			}
			if tc.wantImage {
				if len(items) != 2 {
					t.Fatalf("missing separate image message: %+v", items)
				}
				var parts []ResponsesContentPart
				if err := json.Unmarshal(items[1].Content, &parts); err != nil || len(parts) != 1 || parts[0].ImageURL != "data:image/png;base64,AA==" {
					t.Fatalf("image parts = %+v; err %v", parts, err)
				}
			} else if len(items) != 1 {
				t.Fatalf("extra result items = %+v", items)
			}
		})
	}
}

func TestBridgeRequestOptionsApplyOutputFloorAndReplayPolicy(t *testing.T) {
	req := &AnthropicRequest{
		Model:     "gpt-5.2",
		MaxTokens: 100,
		Messages: []AnthropicMessage{{Role: "assistant", Content: json.RawMessage(
			`[{"type":"thinking","signature":"gAAAA-floor"},{"type":"text","text":"done"}]`)}},
	}
	converted, err := AnthropicToResponsesWithOptions(req, AnthropicToResponsesOptions{MinOutputTokens: 4096, ReplayPolicy: ResponsesReplayPolicy{AllowGPTReasoning: true}})
	if err != nil {
		t.Fatal(err)
	}
	if converted.MaxOutputTokens == nil || *converted.MaxOutputTokens != 4096 {
		t.Fatalf("max_output_tokens = %s, want configured floor 4096", formatOptionalInt(converted.MaxOutputTokens))
	}
	var items []ResponsesInputItem
	if err := json.Unmarshal(converted.Input, &items); err != nil {
		t.Fatal(err)
	}
	if len(items) == 0 || items[0].Type != "reasoning" || items[0].EncryptedContent != "gAAAA-floor" {
		t.Fatalf("GPT reasoning not replayed under combined options: %+v", items)
	}

	defaultFloor, err := AnthropicToResponses(req)
	if err != nil {
		t.Fatal(err)
	}
	if defaultFloor.MaxOutputTokens == nil || *defaultFloor.MaxOutputTokens != DefaultMinMaxOutputTokens {
		t.Fatalf("default wrapper floor = %s, want default %d", formatOptionalInt(defaultFloor.MaxOutputTokens), DefaultMinMaxOutputTokens)
	}
}

func formatOptionalInt(v *int) string {
	if v == nil {
		return "<nil>"
	}
	return strconv.Itoa(*v)
}
