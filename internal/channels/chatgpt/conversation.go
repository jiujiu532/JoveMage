package chatgpt

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/jiujiu532/jovemage/internal/channels"
)

const (
	EventDelta = "conversation.delta"
	EventRaw   = "conversation.raw"
	EventEvent = "conversation.event"
	EventDone  = "conversation.done"
)

type ConversationState struct {
	Text           string
	RawText        string
	ConversationID string
	FileIDs        []string
	SedimentIDs    []string
	Blocked        bool
	ToolInvoked    *bool
	TurnUseCase    string
	Terminal       bool
}

func (s ConversationState) Event(eventType, delta string, raw any) channels.ChatEvent {
	tool := s.ToolInvoked
	return channels.ChatEvent{
		Type:           eventType,
		Text:           s.Text,
		RawText:        s.RawText,
		Delta:          delta,
		ConversationID: s.ConversationID,
		FileIDs:        append([]string(nil), s.FileIDs...),
		SedimentIDs:    append([]string(nil), s.SedimentIDs...),
		Blocked:        s.Blocked,
		ToolInvoked:    tool,
		TurnUseCase:    s.TurnUseCase,
		Terminal:       eventType == EventDone || s.Terminal,
		UpstreamID:     s.ConversationID,
		Raw:            raw,
	}
}

func (s ConversationState) Result(events []channels.ChatEvent) channels.ChatResult {
	return channels.ChatResult{
		Text:           s.Text,
		RawText:        s.RawText,
		ConversationID: s.ConversationID,
		FileIDs:        append([]string(nil), s.FileIDs...),
		SedimentIDs:    append([]string(nil), s.SedimentIDs...),
		Blocked:        s.Blocked,
		ToolInvoked:    s.ToolInvoked,
		TurnUseCase:    s.TurnUseCase,
		Events:         events,
	}
}

const (
	annoStart = ""
	annoEnd   = ""
	annoSep   = ""
)

var (
	fileServiceIDRe   = regexp.MustCompile(`file-service://([A-Za-z0-9_-]+)`)
	realImageFileIDRe = regexp.MustCompile(`\bfile_00000000[a-f0-9]{24}\b`)
	sedimentIDRe      = regexp.MustCompile(`sediment://([A-Za-z0-9_-]+)`)
	conversationIDRe  = regexp.MustCompile(`"conversation_id"\s*:\s*"([^"]+)"`)
	annotationRe      = regexp.MustCompile(annoStart + "([^" + annoEnd + "]*)" + annoEnd)
	danglingAnnoRe    = regexp.MustCompile(annoStart + "[^" + annoEnd + "]*$")
	spacePunctRe      = regexp.MustCompile(`\s+([.,;:!?])`)
)

func ExtractConversationIDs(payload string) (conversationID string, fileIDs, sedimentIDs []string) {
	if match := conversationIDRe.FindStringSubmatch(payload); len(match) == 2 {
		conversationID = match[1]
	}
	addUnique(&fileIDs, fileServiceIDRe.FindAllStringSubmatch(payload, -1), 1)
	addUnique(&fileIDs, realImageFileIDRe.FindAllStringSubmatch(payload, -1), 0)
	addUnique(&sedimentIDs, sedimentIDRe.FindAllStringSubmatch(payload, -1), 1)
	return conversationID, fileIDs, sedimentIDs
}

func addUnique(dst *[]string, matches [][]string, group int) {
	for _, match := range matches {
		value := ""
		if group < len(match) {
			value = match[group]
		}
		if value == "" || contains(*dst, value) {
			continue
		}
		*dst = append(*dst, value)
	}
}

func contains(values []string, needle string) bool {
	for _, value := range values {
		if value == needle {
			return true
		}
	}
	return false
}

func IsImageToolEvent(event map[string]any) bool {
	message := eventMessage(event)
	if message == nil {
		return false
	}
	author, _ := message["author"].(map[string]any)
	role := strings.ToLower(asString(author["role"]))
	if role == "user" {
		return false
	}
	metadata, _ := message["metadata"].(map[string]any)
	if role == "tool" && (asString(metadata["async_task_type"]) == "image_gen" || asBool(metadata["image_gen_async"])) {
		return true
	}
	content, _ := message["content"].(map[string]any)
	if asString(content["content_type"]) != "multimodal_text" {
		return false
	}
	parts, _ := content["parts"].([]any)
	for _, part := range parts {
		object, ok := part.(map[string]any)
		if !ok {
			continue
		}
		if asString(object["content_type"]) == "image_asset_pointer" {
			return true
		}
		pointer := asString(object["asset_pointer"])
		if strings.HasPrefix(pointer, "file-service://") || strings.HasPrefix(pointer, "sediment://") {
			return true
		}
	}
	return false
}

func isUserMessageEvent(event map[string]any) bool {
	message := eventMessage(event)
	if message == nil {
		return false
	}
	author, _ := message["author"].(map[string]any)
	return strings.EqualFold(asString(author["role"]), "user")
}

func eventMessage(event map[string]any) map[string]any {
	if event == nil {
		return nil
	}
	if message, ok := event["message"].(map[string]any); ok {
		return message
	}
	if value, ok := event["v"].(map[string]any); ok {
		if message, ok := value["message"].(map[string]any); ok {
			return message
		}
	}
	return nil
}

func AssistantMessageText(message map[string]any) string {
	content, _ := message["content"].(map[string]any)
	if content == nil {
		return ""
	}
	if parts, ok := content["parts"].([]any); ok {
		var b strings.Builder
		for _, part := range parts {
			if text, ok := part.(string); ok {
				b.WriteString(text)
			}
		}
		if b.Len() > 0 {
			return b.String()
		}
	}
	return asString(content["text"])
}

func StripHistory(text, history string) string {
	for history != "" && strings.HasPrefix(text, history) {
		text = text[len(history):]
	}
	return text
}

func SanitizeOutputText(text string) string {
	text = annotationRe.ReplaceAllStringFunc(text, replaceAnnotation)
	text = danglingAnnoRe.ReplaceAllString(text, "")
	text = spacePunctRe.ReplaceAllString(text, "$1")
	return text
}

func replaceAnnotation(match string) string {
	inner := strings.TrimPrefix(strings.TrimSuffix(match, annoEnd), annoStart)
	parts := strings.Split(inner, annoSep)
	kind := ""
	if len(parts) > 0 {
		kind = strings.ToLower(strings.TrimSpace(parts[0]))
	}
	data := parts[1:]
	switch kind {
	case "url":
		label := ""
		href := ""
		if len(data) > 0 {
			label = data[0]
		}
		if len(data) > 1 {
			href = data[1]
		}
		if label != "" && (strings.HasPrefix(href, "http://") || strings.HasPrefix(href, "https://")) {
			return label + " (" + href + ")"
		}
		if label != "" {
			return label
		}
		return href
	default:
		for _, part := range data {
			value := strings.TrimSpace(part)
			if value != "" && !isInternalAnnotationPart(value) {
				return value
			}
		}
		return ""
	}
}

func isInternalAnnotationPart(part string) bool {
	value := strings.TrimSpace(part)
	if value == "" {
		return true
	}
	lower := strings.ToLower(value)
	if matched, _ := regexp.MatchString(`^turn\d+[a-z]*\d*$`, lower); matched {
		return true
	}
	if matched, _ := regexp.MatchString(`^turn\d+\w*$`, lower); matched {
		return true
	}
	return strings.HasPrefix(lower, "turn") || strings.HasPrefix(lower, "source")
}

type conversationParser struct {
	state        ConversationState
	historyText  string
	history      []string
	historyIndex int
	lastSkipped  string
}

func EventAssistantText(event map[string]any, historyText string) string {
	for _, candidate := range []any{event, event["v"]} {
		object, ok := candidate.(map[string]any)
		if !ok {
			continue
		}
		message, ok := object["message"].(map[string]any)
		if !ok {
			continue
		}
		author, _ := message["author"].(map[string]any)
		if asString(author["role"]) != "assistant" {
			continue
		}
		return StripHistory(AssistantMessageText(message), historyText)
	}
	return ""
}

func AssistantRawText(event map[string]any, currentText, historyText string) string {
	for _, candidate := range []any{event, event["v"]} {
		object, ok := candidate.(map[string]any)
		if !ok {
			continue
		}
		message, ok := object["message"].(map[string]any)
		if !ok {
			continue
		}
		author, _ := message["author"].(map[string]any)
		if asString(author["role"]) != "assistant" {
			continue
		}
		text := AssistantMessageText(message)
		if text != "" {
			return StripHistory(text, historyText)
		}
	}
	return ApplyTextPatch(event, currentText, historyText)
}

func ApplyTextPatch(event map[string]any, currentText, historyText string) string {
	if asString(event["p"]) == "/message/content/parts/0" {
		return applyPatchOp(event, currentText, historyText)
	}
	operations := event["v"]
	if text, ok := operations.(string); ok && currentText != "" && asString(event["p"]) == "" && asString(event["o"]) == "" {
		return currentText + text
	}
	if asString(event["o"]) == "patch" {
		if items, ok := operations.([]any); ok {
			text := currentText
			for _, item := range items {
				if object, ok := item.(map[string]any); ok {
					text = ApplyTextPatch(object, text, historyText)
				}
			}
			return text
		}
	}
	items, ok := operations.([]any)
	if !ok {
		return currentText
	}
	text := currentText
	for _, item := range items {
		if object, ok := item.(map[string]any); ok {
			text = ApplyTextPatch(object, text, historyText)
		}
	}
	return text
}

func applyPatchOp(operation map[string]any, currentText, historyText string) string {
	op := asString(operation["o"])
	value := patchValueString(operation["v"])
	switch op {
	case "append":
		return currentText + value
	case "replace":
		return StripHistory(value, historyText)
	default:
		return currentText
	}
}

// patchValueString 保留 ChatGPT patch value 的原始文本，包括有意义的前导/尾随空格。
// 普通字段使用 asString 的 TrimSpace 语义，但文本 patch 的空格属于输出内容，不能裁剪。
func patchValueString(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return asString(value)
}

func UpdateConversationState(state *ConversationState, payload string, event map[string]any) {
	conversationID, fileIDs, sedimentIDs := ExtractConversationIDs(payload)
	if conversationID != "" && state.ConversationID == "" {
		state.ConversationID = conversationID
	}
	isPatch := event != nil && asString(event["o"]) == "patch"
	isUser := event != nil && isUserMessageEvent(event)
	imageContext := (event != nil && IsImageToolEvent(event)) ||
		(state.ToolInvoked != nil && *state.ToolInvoked && !isUser) ||
		(isPatch && !isUser && (strings.Contains(payload, "asset_pointer") || strings.Contains(payload, "file-service://") || strings.Contains(payload, "sediment://")))
	if imageContext {
		for _, id := range fileIDs {
			if !contains(state.FileIDs, id) {
				state.FileIDs = append(state.FileIDs, id)
			}
		}
		for _, id := range sedimentIDs {
			if !contains(state.SedimentIDs, id) {
				state.SedimentIDs = append(state.SedimentIDs, id)
			}
		}
	}
	if event == nil {
		return
	}
	if id := asString(event["conversation_id"]); id != "" {
		state.ConversationID = id
	}
	if value, ok := event["v"].(map[string]any); ok {
		if id := asString(value["conversation_id"]); id != "" {
			state.ConversationID = id
		}
	}
	if asString(event["type"]) == "moderation" {
		if moderation, ok := event["moderation_response"].(map[string]any); ok {
			if blocked, ok := moderation["blocked"].(bool); ok && blocked {
				state.Blocked = true
			}
		}
	}
	if asString(event["type"]) == "server_ste_metadata" {
		if metadata, ok := event["metadata"].(map[string]any); ok {
			if invoked, ok := metadata["tool_invoked"].(bool); ok {
				state.ToolInvoked = &invoked
			}
			if useCase := asString(metadata["turn_use_case"]); useCase != "" {
				state.TurnUseCase = useCase
			}
		}
	}
}

func ParseConversationPayloads(payloads []string, historyText string, historyMessages []string) []channels.ChatEvent {
	parser := newConversationParser(historyText, historyMessages)
	events := make([]channels.ChatEvent, 0)
	for _, payload := range payloads {
		chunkEvents, done := parser.Consume(payload)
		events = append(events, chunkEvents...)
		if done {
			break
		}
	}
	return events
}

func newConversationParser(historyText string, historyMessages []string) *conversationParser {
	return &conversationParser{
		historyText: historyText,
		history:     append([]string(nil), historyMessages...),
	}
}

func (p *conversationParser) Consume(payload string) ([]channels.ChatEvent, bool) {
	if payload == "" {
		return nil, false
	}
	if payload == "[DONE]" {
		events := make([]channels.ChatEvent, 0, 2)
		if p.state.Text == "" && p.lastSkipped != "" {
			p.state.RawText = p.lastSkipped
			p.state.Text = SanitizeOutputText(p.lastSkipped)
			events = append(events, p.state.Event(EventDelta, p.state.Text, nil))
		}
		p.state.Terminal = true
		events = append(events, p.state.Event(EventDone, "", nil))
		return events, true
	}
	var event map[string]any
	if err := json.Unmarshal([]byte(payload), &event); err != nil {
		UpdateConversationState(&p.state, payload, nil)
		return []channels.ChatEvent{p.state.Event(EventRaw, "", payload)}, false
	}
	UpdateConversationState(&p.state, payload, event)
	fullAssistant := EventAssistantText(event, "")
	if p.historyIndex < len(p.history) &&
		fullAssistant != "" &&
		fullAssistant == p.history[p.historyIndex] &&
		p.state.Text == "" &&
		p.state.RawText == "" {
		p.historyIndex++
		if p.historyIndex >= len(p.history) {
			p.lastSkipped = fullAssistant
		} else {
			p.lastSkipped = ""
		}
		p.state.RawText = ""
		p.state.Text = ""
		return nil, false
	}
	nextRaw := AssistantRawText(event, p.state.RawText, p.historyText)
	nextText := SanitizeOutputText(nextRaw)
	p.state.RawText = nextRaw
	if nextText != p.state.Text {
		p.lastSkipped = ""
		delta := nextText
		if strings.HasPrefix(nextText, p.state.Text) {
			delta = nextText[len(p.state.Text):]
		}
		p.state.Text = nextText
		return []channels.ChatEvent{p.state.Event(EventDelta, delta, event)}, false
	}
	return []channels.ChatEvent{p.state.Event(EventEvent, "", event)}, false
}

func LastState(events []channels.ChatEvent) ConversationState {
	state := ConversationState{}
	if len(events) == 0 {
		return state
	}
	last := events[len(events)-1]
	state.Text = last.Text
	state.RawText = last.RawText
	state.ConversationID = last.ConversationID
	state.FileIDs = append([]string(nil), last.FileIDs...)
	state.SedimentIDs = append([]string(nil), last.SedimentIDs...)
	state.Blocked = last.Blocked
	state.ToolInvoked = last.ToolInvoked
	state.TurnUseCase = last.TurnUseCase
	state.Terminal = last.Terminal
	if state.RawText == "" {
		for i := len(events) - 1; i >= 0; i-- {
			if events[i].RawText != "" {
				state.RawText = events[i].RawText
				break
			}
		}
	}
	return state
}
