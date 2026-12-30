package larkgate

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"strings"

	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"mvdan.cc/sh/v3/syntax"
)

const (
	// EditedCommandWrapPrefix opens the error-notice wrapper around an edited command.
	EditedCommandWrapPrefix = "{ "
	// EditedCommandWrapMiddle joins the edited command to its failure notice.
	EditedCommandWrapMiddle = "\n} || (__persona_rc=$?; printf '\\n%s\\n' "
	// EditedCommandWrapSuffix closes the wrapper and preserves the exit code.
	EditedCommandWrapSuffix = " >&2; exit \"$__persona_rc\")"
)

// gateBodyMax is the most of a JSON body the proxy reads to match it to the rules and to what was confirmed, and so the
// most an edited one may be.
const gateBodyMax = 4 << 20

// WrapEditedCommandWithErrorNotice wraps an already-validated rewritten Bash command so that exit 0 leaves
// stdout/stderr completely unchanged, while any non-zero exit prints the owner's approved edited_text notice to
// stderr and preserves the exact exit code without exiting a persistent shell session.
func WrapEditedCommandWithErrorNotice(command, editedText string) string {
	notice := proto.EditedExecutionErrorNotice(editedText)
	if notice == "" {
		return command
	}
	return EditedCommandWrapPrefix + command + EditedCommandWrapMiddle + ShellSingleQuote(notice) + EditedCommandWrapSuffix
}

// ShellSingleQuote single-quotes s for shell embedding, escaping each apostrophe. Backslashes are preserved
// literally, which matches the edited-command wrapper's notice construction.
func ShellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// EditableTextFields accepts only a JSON object with one top-level text field. Every other field stays as raw JSON
// so mentions and ids are not reserialized or converted through float64. Duplicate keys are not an editable object.
func EditableTextFields(body string) (map[string]json.RawMessage, string, bool) {
	if !InspectableJSONObject([]byte(body)) {
		return nil, "", false
	}
	dec := json.NewDecoder(strings.NewReader(body))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, "", false
	}
	fields := map[string]json.RawMessage{}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, "", false
		}
		name, ok := key.(string)
		if !ok || fields[name] != nil {
			return nil, "", false
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, "", false
		}
		fields[name] = raw
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return nil, "", false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, "", false
	}
	var text string
	if err := json.Unmarshal(fields["text"], &text); err != nil || strings.TrimSpace(text) == "" {
		return nil, "", false
	}
	return fields, text, true
}

// BuildEditedLarkBody rewrites the text field of an editable body and returns the original fields, the original
// text and the re-encoded body.
func BuildEditedLarkBody(oldBody, edited string) (map[string]json.RawMessage, string, []byte, error) {
	oldFields, originalText, ok := EditableTextFields(oldBody)
	if !ok || strings.TrimSpace(edited) == "" {
		return nil, "", nil, fmt.Errorf("edited text must not be empty")
	}
	newFields := maps.Clone(oldFields)
	textJSON, err := json.Marshal(edited)
	if err != nil {
		return nil, "", nil, err
	}
	newFields["text"] = textJSON
	rewrittenBody, err := json.Marshal(newFields)
	if err != nil {
		return nil, "", nil, err
	}
	if len(rewrittenBody) > gateBodyMax {
		return nil, "", nil, fmt.Errorf("the edited body exceeds the maximum allowed size")
	}
	return oldFields, originalText, rewrittenBody, nil
}

// VerifyEditedLarkBody checks the rewritten body carries exactly the requested text and no field changes.
func VerifyEditedLarkBody(oldFields map[string]json.RawMessage, newBody, edited string) error {
	newFields, newText, ok := EditableTextFields(newBody)
	if !ok || newText != edited {
		return fmt.Errorf("the edited body does not carry the requested text")
	}
	if len(newFields) != len(oldFields) {
		return fmt.Errorf("the edited body changed a field other than text")
	}
	for key, before := range oldFields {
		if key == "text" {
			continue
		}
		after, present := newFields[key]
		if !present || !compactJSONEqual(before, after) {
			return fmt.Errorf("the edited body changed a field other than text")
		}
	}
	return nil
}

// compactJSONEqual reports whether two raw JSON values are equal after compacting whitespace.
func compactJSONEqual(a, b json.RawMessage) bool {
	if bytes.Equal(a, b) {
		return true
	}
	var ab, bb bytes.Buffer
	if json.Compact(&ab, a) != nil || json.Compact(&bb, b) != nil {
		return false
	}
	return bytes.Equal(ab.Bytes(), bb.Bytes())
}

// EditableSplice replaces the single literal body word at the given byte span with the shell-quoted rewritten body.
// It validates the span is exactly one plain word carrying old.Body.
func EditableSplice(command string, old LarkCall, start, end int, body string) (string, bool) {
	if start < 0 || end < start || end > len(command) {
		return "", false
	}
	segment := command[start:end]
	tree, err := syntax.NewParser().Parse(strings.NewReader(segment), "")
	if err != nil || len(tree.Stmts) != 1 {
		return "", false
	}
	stmt := tree.Stmts[0]
	call, ok := stmt.Cmd.(*syntax.CallExpr)
	if !ok || stmt.Background || stmt.Coprocess || stmt.Negated || len(stmt.Redirs) != 0 || len(call.Assigns) != 0 || len(call.Args) != 1 {
		return "", false
	}
	value, dynamic := ExecutionWord(call.Args[0])
	if dynamic || value != old.Body {
		return "", false
	}
	return command[:start] + osproc.ShellQuote(body) + command[end:], true
}

// EditableLarkCall reports whether command is a single static, authenticated send or reply call whose JSON body
// carries a single editable top-level text field, and returns the call, the byte span of its literal body word, and
// the original text.
func EditableLarkCall(cfg proto.AssistantLark, command, cwd string, risk LarkRisk, extraPATH LarkExtraPATH) (LarkCall, int, int, string, bool) {
	if !LarkLoneGateCall(command, cfg.Gates) {
		return LarkCall{}, 0, 0, "", false
	}
	v := ClassifyLarkWith(command, cfg.Gates, cwd, risk, extraPATH)
	if v.Deny != "" || v.Other || v.Unparsed || v.Unknown || v.Unsure || len(v.Calls) != 1 {
		return LarkCall{}, 0, 0, "", false
	}
	c := v.Calls[0]
	if c.CLI || c.Gate < 0 || c.Gate >= len(cfg.Gates) || cfg.Gates[c.Gate].Auth == nil || c.RelFile || c.FileBody || c.DataInQuery || c.QueryUnknown {
		return LarkCall{}, 0, 0, "", false
	}
	if kind, _, _ := LarkMessageTarget(c); kind == "" {
		return LarkCall{}, 0, 0, "", false
	}
	_, original, ok := EditableTextFields(c.Body)
	if !ok {
		return LarkCall{}, 0, 0, "", false
	}
	tree, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil || len(tree.Stmts) != 1 {
		return LarkCall{}, 0, 0, "", false
	}
	type bodySpan struct{ start, end int }
	var spans []bodySpan
	syntax.Walk(tree.Stmts[0], func(node syntax.Node) bool {
		if w, ok := node.(*syntax.Word); ok {
			value, dynamic := ExecutionWord(w)
			if !dynamic && value == c.Body {
				spans = append(spans, bodySpan{int(w.Pos().Offset()), int(w.End().Offset())})
			}
		}
		return true
	})
	if len(spans) != 1 {
		return LarkCall{}, 0, 0, "", false
	}
	return c, spans[0].start, spans[0].end, original, true
}
