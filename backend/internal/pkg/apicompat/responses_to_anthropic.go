package apicompat

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"hash"
	"strings"
	"time"
)

// ---------------------------------------------------------------------------
// Non-streaming: ResponsesResponse → AnthropicResponse
// ---------------------------------------------------------------------------

// ResponsesToAnthropic converts a Responses API response directly into an
// Anthropic Messages response. Reasoning output items are mapped to thinking
// blocks; function_call items become tool_use blocks.
func ResponsesToAnthropic(resp *ResponsesResponse, model string) *AnthropicResponse {
	out := &AnthropicResponse{
		ID:    resp.ID,
		Type:  "message",
		Role:  "assistant",
		Model: model,
		Usage: anthropicUsageFromResponsesUsage(nil),
	}

	var blocks []AnthropicContentBlock

	for _, item := range resp.Output {
		switch item.Type {
		case "reasoning":
			reasoningText := responsesReasoningText(item)
			// Always surface encrypted_content as thinking.signature so Claude
			// Code / multi-turn clients can send it back. Signature-only
			// thinking blocks are valid when the model omits a visible summary.
			if reasoningText != "" || strings.TrimSpace(item.EncryptedContent) != "" {
				blocks = append(blocks, AnthropicContentBlock{
					Type:      "thinking",
					Thinking:  reasoningText,
					Signature: item.EncryptedContent,
				})
			}
		case "message":
			for _, part := range item.Content {
				if part.Type == "output_text" && part.Text != "" {
					blocks = append(blocks, AnthropicContentBlock{
						Type: "text",
						Text: part.Text,
					})
				}
			}
		case "function_call":
			blocks = append(blocks, AnthropicContentBlock{
				Type:  "tool_use",
				ID:    fromResponsesCallID(item.CallID),
				Name:  item.Name,
				Input: anthropicToolUseInput(item.Type, item.Name, item.Arguments),
			})
		case "custom_tool_call":
			if !resp.RenderCustomToolCalls || (resp.XAIServerSideSearch && IsServerSideSearchCall(item.Type, item.CallID)) {
				continue
			}
			blocks = append(blocks, AnthropicContentBlock{
				Type:  "tool_use",
				ID:    fromResponsesCallID(item.CallID),
				Name:  item.Name,
				Input: anthropicToolUseInput(item.Type, item.Name, item.Input),
			})
		case "tool_search_call":
			blocks = append(blocks, toolSearchCallToolUse(item))
		case "web_search_call":
			if item.Status != "completed" {
				continue
			}
			toolUseID := "srvtoolu_" + item.ID
			query := ""
			if item.Action != nil {
				query = item.Action.Query
			}
			inputJSON, _ := json.Marshal(map[string]string{"query": query})
			blocks = append(blocks, AnthropicContentBlock{
				Type:  "server_tool_use",
				ID:    toolUseID,
				Name:  "web_search",
				Input: inputJSON,
			})
			blocks = append(blocks, AnthropicContentBlock{
				Type:      "web_search_tool_result",
				ToolUseID: toolUseID,
				Content:   webSearchCallResults(&item),
			})
		}
	}

	if len(blocks) == 0 {
		blocks = append(blocks, AnthropicContentBlock{Type: "text", Text: ""})
	}
	out.Content = blocks

	out.StopReason = AnthropicStopReasonPtr(responsesStatusToAnthropicStopReason(resp.Status, resp.IncompleteDetails, blocks))

	if resp.Usage != nil {
		out.Usage = anthropicUsageFromResponsesUsage(resp.Usage)
	}

	return out
}

func anthropicUsageFromResponsesUsage(usage *ResponsesUsage) AnthropicUsage {
	if usage == nil {
		return AnthropicUsage{CacheCreationInputTokensPresent: true, CacheReadInputTokensPresent: true}
	}

	cachedTokens := 0
	if usage.InputTokensDetails != nil {
		cachedTokens = usage.InputTokensDetails.CachedTokens
	}

	inputTokens := usage.InputTokens - cachedTokens - usage.CacheCreationInputTokens
	if inputTokens < 0 {
		inputTokens = 0
	}

	out := AnthropicUsage{
		InputTokens:                     inputTokens,
		OutputTokens:                    usage.OutputTokens,
		CacheReadInputTokens:            cachedTokens,
		CacheCreationInputTokens:        usage.CacheCreationInputTokens,
		CacheCreationInputTokensPresent: true,
		CacheReadInputTokensPresent:     true,
	}
	if details := usage.OutputTokensDetails; details != nil && details.ReasoningTokens > 0 {
		out.OutputTokensDetails = &AnthropicOutputTokensDetails{ThinkingTokens: min(details.ReasoningTokens, usage.OutputTokens)}
	}
	return out
}

func responsesStatusToAnthropicStopReason(status string, details *ResponsesIncompleteDetails, blocks []AnthropicContentBlock) string {
	switch status {
	case "incomplete":
		if details != nil && details.Reason == "max_output_tokens" {
			return "max_tokens"
		}
		return "end_turn"
	case "completed":
		if containsAnthropicToolUseBlock(blocks) {
			return "tool_use"
		}
		return "end_turn"
	default:
		return "end_turn"
	}
}

func containsAnthropicToolUseBlock(blocks []AnthropicContentBlock) bool {
	for _, block := range blocks {
		if block.Type == "tool_use" {
			return true
		}
	}
	return false
}

// anthropicToolUseInput returns the input of a non-streaming tool_use block,
// which must be a JSON object. An object is kept as it is. A function_call whose
// arguments are not an object (truncated by max_output_tokens, or empty) gets {};
// a custom_tool_call's free-form input is wrapped in the same {"input": ...}
// shape that downgrades a custom tool to a function tool, so that
// extractCustomToolCallInput gives the text back; an empty custom input is {} as
// it is in the streamed tool_use.
func anthropicToolUseInput(itemType, name, raw string) json.RawMessage {
	if trimmed := strings.TrimSpace(raw); strings.HasPrefix(trimmed, "{") && json.Valid([]byte(trimmed)) {
		return sanitizeAnthropicToolUseInput(name, raw)
	}
	if itemType == "custom_tool_call" && raw != "" {
		wrapped, err := json.Marshal(map[string]string{"input": raw})
		if err == nil {
			return wrapped
		}
	}
	return json.RawMessage("{}")
}

func sanitizeAnthropicToolUseInput(name string, raw string) json.RawMessage {
	if name != "Read" || raw == "" {
		return json.RawMessage(raw)
	}

	var input map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &input); err != nil {
		return json.RawMessage(raw)
	}

	if pages, ok := input["pages"]; !ok || string(pages) != `""` {
		return json.RawMessage(raw)
	}

	delete(input, "pages")
	sanitized, err := json.Marshal(input)
	if err != nil {
		return json.RawMessage(raw)
	}
	return sanitized
}

// ---------------------------------------------------------------------------
// Streaming: ResponsesStreamEvent → []AnthropicStreamEvent (stateful converter)
// ---------------------------------------------------------------------------

const (
	responsesPendingLimit = 8 << 20
	responsesItemLimit    = 1024
	responsesPartLimit    = 1024
)

// Keep only pending text. A fixed-size digest reconciles full snapshots against
// the already-delivered prefix without retaining an unbounded response transcript.
type responsesStreamPart struct {
	text             string
	buffer           *strings.Builder
	sent             int
	digest           hash.Hash
	emitted          bool
	closed           bool
	checkTextOnDrain bool
}

// Digests retain identity without retaining arbitrary upstream ID strings.
type responsesStreamID [sha256.Size]byte

func resToAnthID(id string) responsesStreamID {
	if id == "" {
		return responsesStreamID{}
	}
	return sha256.Sum256([]byte(id))
}

type responsesStreamItem struct {
	kind          string
	name          string
	callID        string
	id            string
	query         string
	signature     string
	parts         map[int]*responsesStreamPart
	rawParts      map[int]*responsesStreamPart
	itemKey       responsesStreamID
	doneKey       responsesStreamID
	callKey       responsesStreamID
	next          *responsesStreamItem // reused position, in arrival order
	retired       bool
	blocked       bool
	visible       bool
	args          string
	argsBuffer    *strings.Builder
	argsDone      bool
	searchResults string
	complete      bool
	closed        bool
}

// ResponsesEventToAnthropicState tracks state for converting a sequence of
// Responses SSE events directly into Anthropic SSE events.
type ResponsesEventToAnthropicState struct {
	MessageStartSent    bool
	MessageStopSent     bool
	ContentBlockIndex   int
	HasToolCall         bool
	XAIServerSideSearch bool
	// Err is sticky. The stream consumer must check it after each conversion
	// and stop delivering converter output on failure.
	Err error

	items     map[int]*responsesStreamItem
	synthetic map[int]bool
	reused    map[int]*responsesStreamItem // only positions with a replacement
	itemCount int
	seenCalls map[responsesStreamID]bool
	seenItems map[responsesStreamID]bool
	textIDs   map[responsesStreamID]bool

	phases          map[int]string // upstream message phase per output index (telemetry only)
	sawFunctionCall bool
	maxIndex        int
	terminal        bool
	pendingBytes    int
	active          int
	activeItem      *responsesStreamItem
	blockOpen       bool

	InputTokens              int
	OutputTokens             int
	CacheReadInputTokens     int
	CacheCreationInputTokens int
	OutputTokensDetails      *AnthropicOutputTokensDetails

	ResponseID string
	Model      string
	Created    int64
}

// NewResponsesEventToAnthropicState returns an initialised stream state.
func NewResponsesEventToAnthropicState() *ResponsesEventToAnthropicState {
	return &ResponsesEventToAnthropicState{
		items:   make(map[int]*responsesStreamItem),
		Created: time.Now().Unix(),
	}
}

// ResponsesEventToAnthropicEvents converts a single Responses SSE event into
// zero or more Anthropic SSE events, updating state as it goes.
func ResponsesEventToAnthropicEvents(
	evt *ResponsesStreamEvent,
	state *ResponsesEventToAnthropicState,
) []AnthropicStreamEvent {
	if state.Err != nil || state.MessageStopSent {
		return nil
	}
	resToAnthObservePhase(state, evt)
	resToAnthUsage(state, evt.Usage)
	if evt.Response != nil {
		resToAnthUsage(state, evt.Response.Usage)
	}
	if evt.Type == "response.created" {
		return resToAnthHandleCreated(evt, state)
	}
	switch evt.Type {
	case "response.completed", "response.done", "response.incomplete", "response.failed", "response.cancelled", "response.canceled":
		return resToAnthHandleCompleted(evt, state)
	}
	events := resToAnthHandleItemEvent(evt, state)
	if len(events) > 0 && !state.MessageStartSent {
		events = append(resToAnthHandleCreated(evt, state), events...)
	}
	return events
}

// FinalizeResponsesAnthropicStream emits synthetic termination events if the
// stream ended without a proper completion event.
func FinalizeResponsesAnthropicStream(state *ResponsesEventToAnthropicState) []AnthropicStreamEvent {
	if state.MessageStopSent || state.Err != nil {
		return nil
	}

	var events []AnthropicStreamEvent
	// EOF cannot certify a partially delivered tool call. Only items marked
	// complete by upstream are eligible for emission.
	resToAnthFinishPending(state, false)
	events = append(events, resToAnthDrain(state)...)
	if state.Err != nil {
		return nil
	}
	if !state.MessageStartSent {
		if len(events) == 0 {
			return nil
		}
		events = append(resToAnthHandleCreated(&ResponsesStreamEvent{}, state), events...)
	}
	events = append(events, resToAnthCloseBlock(state)...)

	stopReason := "end_turn"
	if state.HasToolCall {
		stopReason = "tool_use"
	}

	events = append(events,
		AnthropicStreamEvent{
			Type: "message_delta",
			Delta: &AnthropicDelta{
				StopReason: stopReason,
			},
			Usage: &AnthropicUsage{
				InputTokens:                     state.InputTokens,
				OutputTokens:                    state.OutputTokens,
				CacheReadInputTokens:            state.CacheReadInputTokens,
				CacheCreationInputTokens:        state.CacheCreationInputTokens,
				CacheCreationInputTokensPresent: true, CacheReadInputTokensPresent: true,
				OutputTokensDetails: state.OutputTokensDetails,
			},
		},
		AnthropicStreamEvent{Type: "message_stop"},
	)
	state.MessageStopSent = true
	return events
}

// ResponsesAnthropicEventToSSE formats an AnthropicStreamEvent as an SSE line pair.
func ResponsesAnthropicEventToSSE(evt AnthropicStreamEvent) (string, error) {
	data, err := json.Marshal(evt)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("event: %s\ndata: %s\n\n", evt.Type, data), nil
}

// --- internal handlers ---

func resToAnthHandleCreated(evt *ResponsesStreamEvent, state *ResponsesEventToAnthropicState) []AnthropicStreamEvent {
	if evt.Response != nil {
		state.ResponseID = evt.Response.ID
		if state.Model == "" {
			state.Model = evt.Response.Model
		}
	}
	if state.MessageStartSent {
		return nil
	}
	state.MessageStartSent = true
	return []AnthropicStreamEvent{{Type: "message_start", Message: &AnthropicResponse{
		ID: state.ResponseID, Type: "message", Role: "assistant", Content: []AnthropicContentBlock{}, Model: state.Model,
		Usage: anthropicUsageFromResponsesUsage(nil),
	}}}
}

func resToAnthFail(state *ResponsesEventToAnthropicState, format string, args ...any) {
	if state.Err == nil {
		state.Err = fmt.Errorf(format, args...)
		state.items = nil
		state.reused = nil
		state.synthetic = nil
		state.seenCalls = nil
		state.seenItems = nil
		state.textIDs = nil
		state.activeItem = nil
		state.pendingBytes = 0
	}
}

func resToAnthNewItem(state *ResponsesEventToAnthropicState, index int, previous *responsesStreamItem) *responsesStreamItem {
	if state.itemCount >= responsesItemLimit {
		resToAnthFail(state, "Responses stream exceeds %d output items", responsesItemLimit)
		return nil
	}
	item := &responsesStreamItem{}
	state.itemCount++
	if previous != nil {
		previous.next = item
	} else {
		state.items[index] = item
		state.maxIndex = max(state.maxIndex, index+1)
	}
	return item
}

func resToAnthEventItem(state *ResponsesEventToAnthropicState, evt *ResponsesStreamEvent) *responsesStreamItem {
	index := evt.OutputIndex
	if index < 0 || index >= responsesItemLimit {
		resToAnthFail(state, "Responses stream output index %d exceeds limit", index)
		return nil
	}
	item := resToAnthLatestItem(state, index)
	if item != nil {
		full := evt.Item
		if evt.Type != "response.output_item.added" || full == nil || !resToAnthReusesIndex(item, full) {
			return item
		}
		item.closed = true
		// If draining has already passed this slot, the reused item goes at
		// the end. Otherwise it follows the previous item in source order.
		if item.retired {
			index = state.maxIndex
			item = nil
		}
	} else if occupied := state.items[index]; occupied != nil {
		index = state.maxIndex
	}
	item = resToAnthNewItem(state, index, item)
	if item != nil && (index != evt.OutputIndex || state.items[index] != item) {
		if index != evt.OutputIndex {
			if state.synthetic == nil {
				state.synthetic = make(map[int]bool)
			}
			state.synthetic[index] = true
		}
		if state.reused == nil {
			state.reused = make(map[int]*responsesStreamItem)
		}
		state.reused[evt.OutputIndex] = item
	}
	return item
}

func resToAnthLatestItem(state *ResponsesEventToAnthropicState, index int) *responsesStreamItem {
	if item := state.reused[index]; item != nil {
		return item
	}
	if state.synthetic[index] {
		return nil
	}
	return state.items[index]
}

func resToAnthReusesIndex(item *responsesStreamItem, full *ResponsesOutput) bool {
	return (item.kind != "" && item.kind != full.Type) ||
		resToAnthIDConflict(item.itemKey, resToAnthID(full.ID)) ||
		resToAnthIDConflict(item.callKey, resToAnthID(full.CallID))
}

func resToAnthIDConflict(a, b responsesStreamID) bool {
	return a != (responsesStreamID{}) && b != (responsesStreamID{}) && a != b
}

func resToAnthPart(state *ResponsesEventToAnthropicState, item *responsesStreamItem, index int, raw bool) *responsesStreamPart {
	if index < 0 || index >= responsesPartLimit {
		resToAnthFail(state, "Responses stream part index %d exceeds limit", index)
		return nil
	}
	parts := &item.parts
	if raw {
		parts = &item.rawParts
	}
	if part := (*parts)[index]; part != nil {
		return part
	}
	if len(item.parts)+len(item.rawParts) >= responsesPartLimit {
		resToAnthFail(state, "Responses stream exceeds %d parts per item", responsesPartLimit)
		return nil
	}
	if *parts == nil {
		*parts = make(map[int]*responsesStreamPart)
	}
	part := &responsesStreamPart{}
	(*parts)[index] = part
	return part
}

func resToAnthReserve(state *ResponsesEventToAnthropicState, bytes int) bool {
	if state.Err != nil {
		return false
	}
	if bytes > responsesPendingLimit-state.pendingBytes {
		resToAnthFail(state, "Responses stream pending data exceeds %d bytes", responsesPendingLimit)
		return false
	}
	state.pendingBytes += bytes
	return true
}

func resToAnthAppend(state *ResponsesEventToAnthropicState, part *responsesStreamPart, text string) {
	if resToAnthReserve(state, len(text)) {
		part.text = appendStreamString(&part.buffer, part.text, text)
	}
}

func resToAnthRecover(state *ResponsesEventToAnthropicState, part *responsesStreamPart, text string) {
	if part.emitted || len(text) < part.sent+len(part.text) {
		return
	}
	if part.sent > 0 {
		prefix := sha256.Sum256([]byte(text[:part.sent]))
		if !bytes.Equal(prefix[:], part.digest.Sum(nil)) {
			return
		}
	}
	if strings.HasPrefix(text[part.sent:], part.text) {
		resToAnthAppend(state, part, text[part.sent+len(part.text):])
	}
}

func resToAnthReplace(state *ResponsesEventToAnthropicState, target *string, value string) {
	if resToAnthReserve(state, len(value)-len(*target)) {
		*target = value
	}
}

func resToAnthHandleItemEvent(evt *ResponsesStreamEvent, state *ResponsesEventToAnthropicState) []AnthropicStreamEvent {
	switch evt.Type {
	case "response.output_item.added", "response.output_item.done",
		"response.output_text.delta", "response.output_text.done",
		"response.reasoning_summary_text.delta", "response.reasoning_summary_text.done",
		"response.reasoning_text.delta", "response.reasoning_text.done",
		"response.function_call_arguments.delta", "response.function_call_arguments.done",
		"response.custom_tool_call_input.delta", "response.custom_tool_call_input.done":
	default:
		return nil
	}
	item := resToAnthEventItem(state, evt)
	if item == nil {
		return nil
	}
	if item.closed {
		if evt.Type == "response.output_item.done" && evt.Item != nil &&
			item.kind == evt.Item.Type && resToAnthIDConflict(item.callKey, resToAnthID(evt.Item.CallID)) {
			resToAnthFail(state, "Responses stream completed tool call ID conflicts with its initial call ID")
		}
		return nil
	}
	switch evt.Type {
	case "response.output_item.added":
		if evt.Item != nil {
			item.kind = evt.Item.Type
			resToAnthSetIdentity(state, item, evt.Item)
			if state.XAIServerSideSearch && IsServerSideSearchCall(evt.Item.Type, evt.Item.CallID) {
				item.closed, item.blocked = true, true
				break
			}
			if evt.Item.Action != nil {
				resToAnthReplace(state, &item.query, evt.Item.Action.Query)
			}
			resToAnthSignature(state, item, evt.Item.EncryptedContent)
		}
	case "response.output_text.delta", "response.output_text.done", "response.reasoning_summary_text.delta", "response.reasoning_summary_text.done", "response.reasoning_text.delta", "response.reasoning_text.done":
		isText := strings.HasPrefix(evt.Type, "response.output_text")
		partIndex := evt.SummaryIndex
		raw := strings.HasPrefix(evt.Type, "response.reasoning_text")
		if raw {
			partIndex = evt.ContentIndex
		}
		if isText {
			partIndex = evt.ContentIndex
			if item.kind == "" {
				item.kind = "message"
			}
		} else if item.kind == "" {
			item.kind = "reasoning"
		}
		if item.itemKey == (responsesStreamID{}) && evt.ItemID != "" {
			item.itemKey = resToAnthID(evt.ItemID)
			if isText && item.visible {
				state.textIDs[item.itemKey] = true
			}
		}
		part := resToAnthPart(state, item, partIndex, raw)
		if part == nil {
			return nil
		}
		if strings.HasSuffix(evt.Type, ".delta") {
			if !part.closed && !part.emitted {
				resToAnthAppend(state, part, evt.Delta)
			}
		} else {
			resToAnthRecoverPart(state, item, part, evt.Text, isText)
			part.closed = true
		}
	case "response.function_call_arguments.delta", "response.custom_tool_call_input.delta", "response.function_call_arguments.done", "response.custom_tool_call_input.done":
		if item.kind == "" {
			item.kind = "function_call"
			if strings.HasPrefix(evt.Type, "response.custom_tool_call_input") {
				item.kind = "custom_tool_call"
			}
		}
		if evt.ItemID != "" || evt.CallID != "" || evt.Name != "" {
			resToAnthSetIdentity(state, item, &ResponsesOutput{ID: evt.ItemID, CallID: evt.CallID, Name: evt.Name})
		}
		if state.XAIServerSideSearch && IsServerSideSearchCall(item.kind, item.callID) {
			item.closed, item.blocked = true, true
			break
		}
		if strings.HasSuffix(evt.Type, ".delta") {
			if !item.argsDone && resToAnthReserve(state, len(evt.Delta)) {
				item.args = appendStreamString(&item.argsBuffer, item.args, evt.Delta)
			}
		} else {
			args := evt.Arguments
			if evt.Type == "response.custom_tool_call_input.done" {
				args = evt.Input
			}
			resToAnthStoreArgs(state, item, args)
			item.argsDone = true
		}
	case "response.output_item.done":
		if evt.Item != nil {
			resToAnthCompleteItem(state, item, evt.Item)
		}
	}
	if state.Err != nil {
		return nil
	}
	return resToAnthDrain(state)
}

func resToAnthSignature(state *ResponsesEventToAnthropicState, item *responsesStreamItem, signature string) {
	if signature != "" {
		resToAnthReplace(state, &item.signature, signature)
	}
}

func resToAnthStoreArgs(state *ResponsesEventToAnthropicState, item *responsesStreamItem, args string) {
	if args != "" && args != item.args {
		resToAnthReplace(state, &item.args, args)
		item.argsBuffer = nil
	}
}

func resToAnthValidArgs(args string) bool {
	return args == "" || (strings.HasPrefix(strings.TrimSpace(args), "{") && json.Valid([]byte(args)))
}

func resToAnthSetIdentity(state *ResponsesEventToAnthropicState, item *responsesStreamItem, full *ResponsesOutput) {
	if item.name == "" && full.Name != "" {
		resToAnthReplace(state, &item.name, full.Name)
	}
	if item.callKey == (responsesStreamID{}) && full.CallID != "" {
		item.callKey = resToAnthID(full.CallID)
		resToAnthReplace(state, &item.callID, full.CallID)
	}
	if item.itemKey == (responsesStreamID{}) && full.ID != "" {
		item.itemKey = resToAnthID(full.ID)
		if item.kind == "message" && item.visible {
			state.textIDs[item.itemKey] = true
		}
	}
	if item.kind == "web_search_call" && item.id == "" && full.ID != "" {
		resToAnthReplace(state, &item.id, full.ID)
	}
}

func resToAnthRecoverPart(state *ResponsesEventToAnthropicState, item *responsesStreamItem, part *responsesStreamPart, text string, assistantText bool) {
	if assistantText && part.sent == 0 && part.text == "" {
		if !resToAnthNewTextAllowed(state, item) {
			return
		}
		// Check again at emission: an earlier item might still have queued text.
		part.checkTextOnDrain = true
	}
	resToAnthRecover(state, part, text)
}

func resToAnthNewTextAllowed(state *ResponsesEventToAnthropicState, item *responsesStreamItem) bool {
	return len(state.textIDs) == 0 || (item.itemKey != (responsesStreamID{}) && !item.visible &&
		!state.textIDs[item.itemKey] && (item.doneKey == (responsesStreamID{}) || !state.textIDs[item.doneKey]))
}

func resToAnthCompleteItem(state *ResponsesEventToAnthropicState, item *responsesStreamItem, full *ResponsesOutput) {
	if state.Err != nil || (item.kind != "" && full.Type != "" && item.kind != full.Type) {
		return
	}
	if resToAnthIDConflict(item.callKey, resToAnthID(full.CallID)) {
		resToAnthFail(state, "Responses stream completed tool call ID conflicts with its initial call ID")
		return
	}
	if item.name != "" && full.Name != "" && item.name != full.Name {
		resToAnthFail(state, "Responses stream completed tool name conflicts with its initial name")
		return
	}
	if len(full.Content) > responsesPartLimit || len(full.Summary) > responsesPartLimit {
		resToAnthFail(state, "Responses stream exceeds %d parts per item", responsesPartLimit)
		return
	}
	if item.kind == "" {
		item.kind = full.Type
	}
	resToAnthSetIdentity(state, item, full)
	if full.ID != "" {
		item.doneKey = resToAnthID(full.ID)
	}
	if state.XAIServerSideSearch && IsServerSideSearchCall(full.Type, full.CallID) {
		item.closed, item.blocked = true, true
		return
	}
	if full.Action != nil && item.query != full.Action.Query {
		resToAnthReplace(state, &item.query, full.Action.Query)
	}
	switch item.kind {
	case "message":
		resToAnthRecoverParts(state, item, full.Content, "output_text", false, true)
	case "reasoning":
		for i, summary := range full.Summary {
			if summary.Type != "summary_text" || summary.Text == "" {
				continue
			}
			part := resToAnthPart(state, item, i, false)
			if part == nil {
				return
			}
			resToAnthRecover(state, part, summary.Text)
			part.closed = true
		}
		if len(item.parts) == 0 {
			resToAnthRecoverParts(state, item, full.Content, "reasoning_text", true, false)
		}
		resToAnthSignature(state, item, full.EncryptedContent)
	case "function_call", "custom_tool_call":
		switch full.Status {
		case "", "completed", "in_progress":
			if state.seenCalls[item.callKey] || state.seenItems[item.itemKey] {
				break
			}
			args := full.Arguments
			if item.kind == "custom_tool_call" {
				args = full.Input
			}
			resToAnthStoreArgs(state, item, args)
			if full.Status == "in_progress" {
				return
			}
			if item.kind == "function_call" && !resToAnthValidArgs(item.args) {
				if full.Status == "completed" {
					resToAnthFail(state, "invalid completed function call JSON object")
				}
				return
			}
			item.complete = state.Err == nil
		}
	case "tool_search_call":
		if full.Status == "" || full.Status == "completed" {
			resToAnthReplace(state, &item.args, full.Arguments)
			item.complete = state.Err == nil
		}
	case "web_search_call":
		if full.Status == "completed" {
			resToAnthReplace(state, &item.searchResults, string(webSearchCallResults(full)))
			item.complete = state.Err == nil
		}
	}
	item.closed = true
}

func resToAnthRecoverParts(state *ResponsesEventToAnthropicState, item *responsesStreamItem, content []ResponsesContentPart, kind string, raw, assistantText bool) {
	for i, c := range content {
		if c.Type != kind {
			continue
		}
		part := resToAnthPart(state, item, i, raw)
		if part == nil {
			return
		}
		resToAnthRecoverPart(state, item, part, c.Text, assistantText)
		part.closed = true
	}
}

func resToAnthCloseBlock(state *ResponsesEventToAnthropicState) []AnthropicStreamEvent {
	if !state.blockOpen {
		return nil
	}
	idx := state.ContentBlockIndex
	state.ContentBlockIndex++
	state.blockOpen = false
	return []AnthropicStreamEvent{{Type: "content_block_stop", Index: &idx}}
}

func resToAnthStartBlock(state *ResponsesEventToAnthropicState, block AnthropicContentBlock) AnthropicStreamEvent {
	idx := state.ContentBlockIndex
	state.blockOpen = true
	return AnthropicStreamEvent{Type: "content_block_start", Index: &idx, ContentBlock: &block}
}

func resToAnthDelta(state *ResponsesEventToAnthropicState, delta AnthropicDelta) AnthropicStreamEvent {
	idx := state.ContentBlockIndex
	return AnthropicStreamEvent{Type: "content_block_delta", Index: &idx, Delta: &delta}
}

func resToAnthDrain(state *ResponsesEventToAnthropicState) []AnthropicStreamEvent {
	var events []AnthropicStreamEvent
	for state.active < state.maxIndex {
		item := state.activeItem
		if item == nil {
			item = state.items[state.active]
		}
		if item == nil {
			if !state.terminal {
				return events
			}
			state.active++
			continue
		}
		switch item.kind {
		case "message", "reasoning":
			parts := item.parts
			if item.kind == "reasoning" && len(parts) == 0 {
				if !item.closed {
					return events // raw reasoning is a fallback if no summary arrives
				}
				parts = item.rawParts
			}
			allowRecoveredText := resToAnthNewTextAllowed(state, item)
			// Later parts wait for earlier parts to finish before emitting deltas.
			for index := 0; index < responsesPartLimit; index++ {
				part := parts[index]
				if part == nil {
					if !item.closed {
						break
					}
					continue
				}
				if part.emitted {
					continue
				}
				if part.checkTextOnDrain && !allowRecoveredText {
					continue
				}
				if len(part.text) > 0 {
					if !state.blockOpen {
						block := AnthropicContentBlock{Type: "text"}
						if item.kind == "reasoning" {
							block.Type = "thinking"
						}
						events = append(events, resToAnthStartBlock(state, block))
					}
					text := part.text
					part.sent += len(text)
					if part.digest == nil {
						part.digest = sha256.New()
					}
					_, _ = part.digest.Write([]byte(text))
					state.pendingBytes -= len(text)
					part.text = ""
					part.buffer = nil
					if item.kind == "reasoning" {
						events = append(events, resToAnthDelta(state, AnthropicDelta{Type: "thinking_delta", Thinking: text}))
					} else {
						if state.textIDs == nil {
							state.textIDs = make(map[responsesStreamID]bool)
						}
						state.textIDs[item.itemKey] = true
						if item.doneKey != (responsesStreamID{}) {
							state.textIDs[item.doneKey] = true
						}
						item.visible = true
						events = append(events, resToAnthDelta(state, AnthropicDelta{Type: "text_delta", Text: text}))
					}
				}
				if !part.closed && !item.closed {
					break
				}
				if item.kind == "message" && (item.closed || parts[index+1] != nil) {
					events = append(events, resToAnthCloseBlock(state)...)
					part.emitted = true
				}
			}
			if !item.closed {
				return events
			}
			if item.kind == "reasoning" && strings.TrimSpace(item.signature) != "" {
				if !state.blockOpen {
					events = append(events, resToAnthStartBlock(state, AnthropicContentBlock{Type: "thinking"}))
				}
				events = append(events, resToAnthDelta(state, AnthropicDelta{Type: "signature_delta", Signature: item.signature}))
			}
			item.visible = item.visible || state.blockOpen
			events = append(events, resToAnthCloseBlock(state)...)
		case "function_call", "custom_tool_call", "tool_search_call":
			if !item.closed {
				return events
			}
			if !item.complete || state.seenCalls[item.callKey] || state.seenItems[item.itemKey] {
				break
			}
			if item.callKey != (responsesStreamID{}) {
				if state.seenCalls == nil {
					state.seenCalls = make(map[responsesStreamID]bool)
				}
				state.seenCalls[item.callKey] = true
			}
			events = append(events, resToAnthCloseBlock(state)...)
			item.visible = true
			block := AnthropicContentBlock{Type: "tool_use", ID: fromResponsesCallID(item.callID), Name: item.name}
			var args json.RawMessage
			if item.kind == "tool_search_call" {
				block = toolSearchCallToolUse(ResponsesOutput{CallID: item.callID, Arguments: item.args})
				args = block.Input
			} else {
				args = anthropicToolUseInput(item.kind, item.name, item.args)
			}
			block.Input = json.RawMessage("{}")
			idx := state.ContentBlockIndex
			events = append(events,
				AnthropicStreamEvent{Type: "content_block_start", Index: &idx, ContentBlock: &block},
				AnthropicStreamEvent{Type: "content_block_delta", Index: &idx, Delta: &AnthropicDelta{Type: "input_json_delta", PartialJSON: string(args)}},
				AnthropicStreamEvent{Type: "content_block_stop", Index: &idx})
			state.ContentBlockIndex++
			state.HasToolCall = true
		case "web_search_call":
			if !item.closed {
				return events
			}
			if item.complete {
				events = append(events, resToAnthCloseBlock(state)...)
				item.visible = true
				toolUseID := "srvtoolu_" + item.id
				inputJSON, _ := json.Marshal(map[string]string{"query": item.query})
				idx := state.ContentBlockIndex
				events = append(events, AnthropicStreamEvent{Type: "content_block_start", Index: &idx, ContentBlock: &AnthropicContentBlock{Type: "server_tool_use", ID: toolUseID, Name: "web_search", Input: inputJSON}}, AnthropicStreamEvent{Type: "content_block_stop", Index: &idx})
				state.ContentBlockIndex++
				resultIdx := state.ContentBlockIndex
				events = append(events, AnthropicStreamEvent{Type: "content_block_start", Index: &resultIdx, ContentBlock: &AnthropicContentBlock{Type: "web_search_tool_result", ToolUseID: toolUseID, Content: json.RawMessage(item.searchResults)}}, AnthropicStreamEvent{Type: "content_block_stop", Index: &resultIdx})
				state.ContentBlockIndex++
			}
		default:
			if !item.closed {
				return events
			}
		}
		if item.visible && (item.itemKey != (responsesStreamID{}) || item.doneKey != (responsesStreamID{})) {
			if state.seenItems == nil {
				state.seenItems = make(map[responsesStreamID]bool)
			}
			if item.itemKey != (responsesStreamID{}) {
				state.seenItems[item.itemKey] = true
			}
			if item.doneKey != (responsesStreamID{}) {
				state.seenItems[item.doneKey] = true
				if item.kind == "message" {
					state.textIDs[item.doneKey] = true
				}
			}
		}
		resToAnthRetire(state, item)
		state.activeItem = item.next
		if state.activeItem == nil {
			state.active++
		}
	}
	return events
}

func resToAnthRetire(state *ResponsesEventToAnthropicState, item *responsesStreamItem) {
	state.pendingBytes -= len(item.name) + len(item.callID) + len(item.id) + len(item.query) + len(item.signature) + len(item.args) + len(item.searchResults)
	for _, parts := range []map[int]*responsesStreamPart{item.parts, item.rawParts} {
		for _, part := range parts {
			state.pendingBytes -= len(part.text)
		}
	}
	*item = responsesStreamItem{
		kind: item.kind, itemKey: item.itemKey, doneKey: item.doneKey, callKey: item.callKey,
		next: item.next, closed: true, retired: true, visible: item.visible, blocked: item.blocked,
	}
}

func resToAnthUsage(state *ResponsesEventToAnthropicState, usage *ResponsesUsage) {
	if usage == nil {
		return
	}
	converted := anthropicUsageFromResponsesUsage(usage)
	state.InputTokens = converted.InputTokens
	state.OutputTokens = converted.OutputTokens
	state.CacheReadInputTokens = converted.CacheReadInputTokens
	state.CacheCreationInputTokens = converted.CacheCreationInputTokens
	state.OutputTokensDetails = converted.OutputTokensDetails
}

// Build the terminal identity index once. The item chains include bounded
// tombstones so a shifted snapshot can still match an already drained item.
func resToAnthTerminalItems(state *ResponsesEventToAnthropicState, output []ResponsesOutput, completed bool) {
	terminalOnlyText := len(state.textIDs) == 0
	if terminalOnlyText {
		for _, head := range state.items {
			for item := head; item != nil; item = item.next {
				if item.kind != "message" {
					continue
				}
				for _, part := range item.parts {
					if part.text != "" {
						terminalOnlyText = false
					}
				}
			}
		}
	}
	if len(output) > responsesItemLimit {
		resToAnthFail(state, "Responses stream exceeds %d output items", responsesItemLimit)
		return
	}
	byCall := make(map[responsesStreamID]*responsesStreamItem)
	byID := make(map[responsesStreamID]*responsesStreamItem)
	indexItem := func(item *responsesStreamItem) {
		if item.callKey != (responsesStreamID{}) && (byCall[item.callKey] == nil || !item.retired) {
			byCall[item.callKey] = item
		}
		if item.itemKey != (responsesStreamID{}) {
			byID[item.itemKey] = item
		}
		if item.doneKey != (responsesStreamID{}) {
			byID[item.doneKey] = item
		}
	}
	for index := 0; index < state.maxIndex; index++ {
		for item := state.items[index]; item != nil; item = item.next {
			indexItem(item)
		}
	}
	for position := range output {
		full := &output[position]
		if !completed && full.Type != "message" && full.Type != "reasoning" {
			continue
		}
		callKey, itemKey := resToAnthID(full.CallID), resToAnthID(full.ID)
		if state.seenCalls[callKey] || state.seenItems[itemKey] {
			continue
		}
		item := byCall[callKey]
		if item == nil {
			item = byID[itemKey]
		}
		if item == nil {
			candidate := resToAnthLatestItem(state, position)
			if candidate != nil && candidate.kind == full.Type &&
				!resToAnthIDConflict(candidate.callKey, callKey) && !resToAnthIDConflict(candidate.itemKey, itemKey) {
				item = candidate
			}
		}
		if item != nil && item.kind == full.Type && resToAnthIDConflict(item.callKey, callKey) {
			resToAnthFail(state, "Responses stream completed tool call ID conflicts with its initial call ID")
			return
		}
		if item != nil && item.blocked {
			continue
		}
		if item != nil && item.closed {
			if item.kind != "message" || item.visible || len(full.Content) == 0 {
				continue
			}
			if item.retired {
				// Move an empty tombstone to the pending tail without counting
				// it as another source item or reopening an emitted block.
				recovered := *item
				recovered.next, recovered.retired = nil, false
				item = &recovered
				state.items[state.maxIndex] = item
				state.maxIndex++
			}
		} else if item == nil {
			index := position
			if index < state.active || state.items[index] != nil {
				index = state.maxIndex
			}
			item = resToAnthNewItem(state, index, nil)
		}
		if item == nil {
			return
		}
		resToAnthCompleteItem(state, item, full)
		if terminalOnlyText && item.kind == "message" {
			// Preserve all text parts of a terminal-only snapshot as one recovery batch.
			for _, part := range item.parts {
				part.checkTextOnDrain = false
			}
		}
		if state.Err != nil {
			return
		}
		indexItem(item)
	}
}

func resToAnthHandleCompleted(evt *ResponsesStreamEvent, state *ResponsesEventToAnthropicState) []AnthropicStreamEvent {
	completed := evt.Type == "response.completed" || evt.Type == "response.done"
	if evt.Response != nil && evt.Response.Status != "" {
		completed = completed && evt.Response.Status == "completed"
	}
	if evt.Response != nil {
		resToAnthTerminalItems(state, evt.Response.Output, completed)
	}
	if state.Err != nil {
		return nil
	}
	resToAnthFinishPending(state, completed)
	if state.Err != nil {
		return nil
	}
	events := resToAnthHandleCreated(evt, state)
	events = append(events, resToAnthDrain(state)...)
	if state.Err != nil {
		return nil
	}
	events = append(events, resToAnthCloseBlock(state)...)
	stopReason := "end_turn"
	if evt.Response != nil && evt.Response.Status == "incomplete" && evt.Response.IncompleteDetails != nil && evt.Response.IncompleteDetails.Reason == "max_output_tokens" {
		stopReason = "max_tokens"
	} else if completed && state.HasToolCall {
		stopReason = "tool_use"
	}
	events = append(events,
		AnthropicStreamEvent{Type: "message_delta", Delta: &AnthropicDelta{StopReason: stopReason}, Usage: &AnthropicUsage{
			InputTokens: state.InputTokens, OutputTokens: state.OutputTokens, CacheReadInputTokens: state.CacheReadInputTokens, CacheCreationInputTokens: state.CacheCreationInputTokens,
			CacheCreationInputTokensPresent: true, CacheReadInputTokensPresent: true,
			OutputTokensDetails: state.OutputTokensDetails,
		}}, AnthropicStreamEvent{Type: "message_stop"})
	state.MessageStopSent = true
	return events
}

// Only a successful terminal event can certify a call without an item done.
func resToAnthFinishPending(state *ResponsesEventToAnthropicState, completed bool) {
	state.terminal = true
	for _, head := range state.items {
		for item := head; item != nil; item = item.next {
			if item.closed {
				continue
			}
			if completed && !state.seenCalls[item.callKey] && !state.seenItems[item.itemKey] {
				switch item.kind {
				case "function_call":
					if !resToAnthValidArgs(item.args) {
						resToAnthFail(state, "invalid completed function call JSON object")
						return
					}
					item.complete = item.name != ""
				case "custom_tool_call":
					item.complete = item.argsDone && item.name != "" &&
						(!state.XAIServerSideSearch || !IsServerSideSearchCall(item.kind, item.callID))
				}
			}
			item.closed = true
		}
	}
}
