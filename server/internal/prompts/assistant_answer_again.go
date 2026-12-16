package prompts

import "strings"

// AssistantAnswerAgainDangling is one tool call whose result was never durably
// recorded because the process was killed while it ran.
type AssistantAnswerAgainDangling struct {
	Name    string
	Summary string
}

// AssistantAnswerAgain asks for a single written reply to the owner's last input.
// Interrupted selects the restart-resume wording instead of the ordinary empty-turn
// re-ask. Dangling names unknown-result calls so the model never assumes a side effect
// succeeded or blindly repeats a write. The fenced continuation mounts no tools: a call
// with a recorded result is never re-executed by --resume, while a dangling call can
// only be reasoned about from the surviving record and must be reported as unknown when
// its effect cannot be confirmed.
type AssistantAnswerAgain struct {
	Language    string
	Interrupted bool
	Dangling    []AssistantAnswerAgainDangling
}

func RenderAssistantAnswerAgain(m AssistantAnswerAgain) string {
	// The dangling list is rendered outside the template to keep the three-language
	// branches simple; the section itself carries the same language as the prompt.
	section := renderDanglingSection(m.Language, m.Dangling)
	return render("assistant/answer_again", struct {
		Language        string
		Interrupted     bool
		DanglingSection string
	}{m.Language, m.Interrupted, section})
}

func renderDanglingSection(language string, calls []AssistantAnswerAgainDangling) string {
	if len(calls) == 0 {
		return ""
	}
	var head, action string
	switch language {
	case "简体中文", "zh-Hans", "zh":
		head = "以下工具调用在被杀时正在执行，结果没有落盘，是否已经生效未知：\n"
		action = "本次续跑不挂载工具，无法发起核实或重做。请依据对话中已有的记录判断；无法确认（尤其写操作）时不要断言成功或声称已完成，应明确说明该操作结果未知、需要人工核实。"
	case "日本語", "ja":
		head = "次のツール呼び出しは実行中に停止され、結果が保存されていないため、効果の有無が不明です。\n"
		action = "この再開ではツールを使えないため、確認や再実行はできません。会話の記録から判断し、確認できない書き込みは成功とも完了とも言わず、結果不明で人手の確認が必要だと明記してください。"
	default:
		head = "The following tool calls were running when the process was killed and their result was never recorded, so whether they took effect is unknown:\n"
		action = "This continuation mounts no tools, so it cannot verify or redo anything. Judge from the records already in the conversation; if you cannot confirm a write, do not claim success or completion — state that the outcome is unknown and needs a human check."
	}
	var b strings.Builder
	b.WriteString(head)
	for _, c := range calls {
		b.WriteString("- ")
		b.WriteString(c.Name)
		if c.Summary != "" {
			switch language {
			case "简体中文", "zh-Hans", "zh":
				b.WriteString("（参数摘要：")
			case "日本語", "ja":
				b.WriteString("（引数: ")
			default:
				b.WriteString(" (arguments: ")
			}
			b.WriteString(c.Summary)
			b.WriteString("）")
		}
		b.WriteByte('\n')
	}
	b.WriteString(action)
	return strings.TrimRight(b.String(), "\n")
}
