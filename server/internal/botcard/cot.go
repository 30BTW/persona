package botcard

import (
	"encoding/json"
	"path"
	"strings"
	"time"
	"unicode/utf8"
)

// An agent message (the open platform's message_cot): Feishu draws it as its own collapsible process bubble — one
// line ("Task completed >" once it ends) that opens onto the process, each paragraph followed by its folded tool calls. It
// is created empty, then fed AG-UI events (PUT, at most 50 a call), and ends with RUN_FINISHED (or Complete when it
// went wrong). Clients older than PC 7.70 / mobile 7.74 get a plain post Feishu writes itself.

// CotEvent is one AG-UI event of an agent message.
type CotEvent struct {
	Type      string `json:"event_type"`
	Content   string `json:"content"` // the event's JSON
	Timestamp int64  `json:"timestamp"`
}

// cotMaxEventBytes is Feishu's single-event content byte ceiling for message_cot appends.
const cotMaxEventBytes = 4096

func cotEvent(typ string, content any) CotEvent {
	b, _ := json.Marshal(content)
	return CotEvent{Type: typ, Content: string(b), Timestamp: time.Now().UnixMilli()}
}

// CotRunStarted opens the run without opening a reasoning span yet.
func CotRunStarted(threadID, runID string) CotEvent {
	return cotEvent("RUN_STARTED", map[string]string{"threadId": threadID, "runId": runID})
}

// CotReasoningStart opens a reasoning span (first: the first reasoning paragraph's id).
func CotReasoningStart(first string) CotEvent {
	return cotEvent("REASONING_START", map[string]string{"messageId": first})
}

// CotStart opens the run and its process (threadID: the conversation, runID: the turn, first: the first paragraph's id).
func CotStart(threadID, runID, first string) []CotEvent {
	return []CotEvent{CotRunStarted(threadID, runID), CotReasoningStart(first)}
}

// CotParagraph is one paragraph of internal reasoning, split on UTF-8 rune boundaries so every
// REASONING_MESSAGE_CONTENT event stays within Feishu's 4096-byte single-event ceiling.
func CotParagraph(id, text string) []CotEvent {
	out := []CotEvent{cotEvent("REASONING_MESSAGE_START", map[string]string{"messageId": id, "role": "reasoning"})}
	chunks := cotSplitDelta(id, text)
	if len(chunks) == 0 {
		out = append(out, cotEvent("REASONING_MESSAGE_CONTENT", map[string]string{"messageId": id, "delta": ""}))
	} else {
		for _, chunk := range chunks {
			out = append(out, cotEvent("REASONING_MESSAGE_CONTENT", map[string]string{"messageId": id, "delta": chunk}))
		}
	}
	return append(out, cotEvent("REASONING_MESSAGE_END", map[string]string{"messageId": id}))
}

// CotToolCall is a tool call under paragraph parent. Feishu draws only its title (not its arguments), so what it did
// goes there; icon is one of bash, write, read, search, task, default.
func CotToolCall(id, parent, name, title, icon string) []CotEvent {
	start := map[string]string{"toolCallId": id, "toolCallName": name, "title": title, "icon": icon}
	if parent != "" {
		start["parentMessageId"] = parent
	}
	return []CotEvent{cotEvent("TOOL_CALL_START", start), cotEvent("TOOL_CALL_END", map[string]string{"toolCallId": id})}
}

// CotToolResult settles a tool call: its output as code (defaulting to plaintext), or a line of text (an empty output
// still needs one, or the call keeps spinning).
func CotToolResult(id, output string, code bool) CotEvent {
	return CotToolResultWithLanguage(id, output, code, "")
}

// CotToolResultWithLanguage settles a tool call with a whitelisted syntax-highlighting language for code outputs.
func CotToolResultWithLanguage(id, output string, code bool, language string) CotEvent {
	body := map[string]string{"type": "text", "text": output}
	if code {
		body = map[string]string{"type": "code", "code": output, "language": NormalizeCotCodeLanguage(language)}
	}
	b, _ := json.Marshal(body)
	return cotEvent("TOOL_CALL_RESULT", map[string]string{"messageId": "tr-" + id, "toolCallId": id, "role": "tool", "content": string(b)})
}

// NormalizeCotCodeLanguage maps a language name or file extension into the whitelisted Feishu code-block language set,
// defaulting any unrecognized value to "plaintext".
func NormalizeCotCodeLanguage(lang string) string {
	s := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(lang, ".")))
	switch s {
	case "bash", "sh", "zsh", "shell", "shellscript", "fish":
		return "bash"
	case "go", "golang":
		return "go"
	case "typescript", "ts", "tsx", "mts", "cts":
		return "typescript"
	case "javascript", "js", "jsx", "mjs", "cjs":
		return "javascript"
	case "python", "py", "pyi":
		return "python"
	case "rust", "rs":
		return "rust"
	case "swift":
		return "swift"
	case "kotlin", "kt", "kts":
		return "kotlin"
	case "java":
		return "java"
	case "c", "h":
		return "c"
	case "cpp", "c++", "cc", "cxx", "hpp", "hh":
		return "cpp"
	case "csharp", "cs", "c#":
		return "csharp"
	case "ruby", "rb":
		return "ruby"
	case "php":
		return "php"
	case "html", "htm":
		return "html"
	case "css":
		return "css"
	case "scss", "sass":
		return "scss"
	case "json", "jsonc", "jsonl":
		return "json"
	case "yaml", "yml":
		return "yaml"
	case "toml":
		return "toml"
	case "xml", "svg":
		return "xml"
	case "sql":
		return "sql"
	case "markdown", "md", "mdx":
		return "markdown"
	case "dockerfile", "docker":
		return "dockerfile"
	case "makefile", "mk":
		return "makefile"
	case "diff", "patch":
		return "diff"
	case "graphql", "gql":
		return "graphql"
	case "plaintext", "text", "txt":
		return "plaintext"
	}
	return "plaintext"
}

// InferCotToolLanguage chooses a whitelisted code-block language from a tool's name and path-like JSON arguments,
// defaulting to "plaintext".
func InferCotToolLanguage(toolName string, toolInput json.RawMessage) string {
	if len(toolInput) > 0 {
		var args map[string]any
		if json.Unmarshal(toolInput, &args) == nil {
			for _, key := range []string{"file_path", "path", "filepath", "file", "target_file", "filename", "notebook_path"} {
				if v, ok := args[key].(string); ok && strings.TrimSpace(v) != "" {
					if lang := languageFromPath(v); lang != "plaintext" {
						return lang
					}
				}
			}
			for _, key := range []string{"language", "lang"} {
				if v, ok := args[key].(string); ok && strings.TrimSpace(v) != "" {
					if lang := NormalizeCotCodeLanguage(v); lang != "plaintext" {
						return lang
					}
				}
			}
		}
	}
	n := strings.ToLower(toolName)
	switch {
	case strings.Contains(n, "bash") || strings.Contains(n, "shell") || strings.Contains(n, "command") || strings.Contains(n, "terminal") || strings.Contains(n, "exec"):
		return "bash"
	case strings.Contains(n, "sql"):
		return "sql"
	case strings.Contains(n, "json"):
		return "json"
	case strings.Contains(n, "yaml"):
		return "yaml"
	}
	return "plaintext"
}

func languageFromPath(p string) string {
	p = strings.ReplaceAll(strings.TrimSpace(p), `\`, "/")
	base := strings.ToLower(path.Base(p))
	switch base {
	case "dockerfile":
		return "dockerfile"
	case "makefile", "gnumakefile":
		return "makefile"
	}
	if ext := path.Ext(base); ext != "" {
		return NormalizeCotCodeLanguage(ext)
	}
	return "plaintext"
}

// IsCotAlreadyTerminal reports whether err indicates Feishu's agent message is already in a terminal state.
func IsCotAlreadyTerminal(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "cot already in terminal state")
}

// CotReasoningEnd closes the process (last: its last paragraph's id) and leaves the run open.
func CotReasoningEnd(last string) CotEvent {
	return cotEvent("REASONING_END", map[string]string{"messageId": last})
}

// CotText is an assistant text message (mid-turn narration or final answer): START (role assistant), CONTENT in
// UTF-8 rune-safe deltas staying within Feishu's 4096-byte single-event ceiling, END. Nil for an empty text.
func CotText(id, text string) []CotEvent {
	if text == "" {
		return nil
	}
	out := []CotEvent{cotEvent("TEXT_MESSAGE_START", map[string]string{"messageId": id, "role": "assistant"})}
	for _, chunk := range cotSplitDelta(id, text) {
		out = append(out, cotEvent("TEXT_MESSAGE_CONTENT", map[string]string{"messageId": id, "delta": chunk}))
	}
	return append(out, cotEvent("TEXT_MESSAGE_END", map[string]string{"messageId": id}))
}

// cotSplitDelta splits text on UTF-8 rune boundaries so each marshaled {"delta":chunk,"messageId":id} event payload
// stays at or below cotMaxEventBytes bytes.
func cotSplitDelta(id, text string) []string {
	if text == "" {
		return nil
	}
	base, _ := json.Marshal(map[string]string{"messageId": id, "delta": ""})
	budget := cotMaxEventBytes - len(base)
	if budget < 64 {
		budget = 64
	}
	var chunks []string
	start, used := 0, 0
	for i := 0; i < len(text); {
		r, sz := utf8.DecodeRuneInString(text[i:])
		cost := cotJSONRuneBytes(r)
		if used > 0 && used+cost > budget {
			chunks = append(chunks, text[start:i])
			start = i
			used = 0
		}
		used += cost
		i += sz
	}
	if start < len(text) {
		chunks = append(chunks, text[start:])
	}
	return chunks
}

func cotJSONRuneBytes(r rune) int {
	switch r {
	case '"', '\\', '\b', '\f', '\n', '\r', '\t':
		return 2
	case '<', '>', '&', '\u2028', '\u2029':
		return 6
	}
	if r < 0x20 {
		return 6
	}
	if r == utf8.RuneError {
		return 3
	}
	return utf8.RuneLen(r)
}

// CotRunFinished ends the run, which Feishu then shows as done.
func CotRunFinished(threadID, runID string) CotEvent {
	return cotEvent("RUN_FINISHED", map[string]string{"threadId": threadID, "runId": runID, "status": "done"})
}

// CotFinish closes the process (last: the last paragraph's id) and the run, which Feishu then shows as done.
func CotFinish(threadID, runID, last string) []CotEvent {
	return []CotEvent{CotReasoningEnd(last), CotRunFinished(threadID, runID)}
}

// CotFinishWithAnswer closes the process, writes the answer and ends the run.
func CotFinishWithAnswer(threadID, runID, last, answerID, text string) []CotEvent {
	return append(append([]CotEvent{CotReasoningEnd(last)}, CotText(answerID, text)...), CotRunFinished(threadID, runID))
}
