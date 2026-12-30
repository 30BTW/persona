package hooks

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// The dialogs are Claude Code's own screens; the asks are what its hooks sent for them, and for others.
func TestReplaced(t *testing.T) {
	dialog := func(name string) *screen.Dialog {
		b, err := os.ReadFile("../../screen/testdata/" + name + ".txt")
		if err != nil {
			t.Fatal(err)
		}
		d := screen.ParseDialog(string(b))
		if d == nil {
			t.Fatalf("%s shows no dialog", name)
		}
		return d
	}
	bash := func(command string) proto.Interaction {
		input, _ := json.Marshal(map[string]string{"command": command})
		return proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", ToolInput: input}
	}
	question := func(text string, labels ...string) proto.Question {
		q := proto.Question{Question: text}
		for _, l := range labels {
			q.Options = append(q.Options, proto.QuestionOption{Label: l})
		}
		return q
	}
	questionDesc := func(text string, options ...proto.QuestionOption) proto.Question {
		return proto.Question{Question: text, Options: options}
	}
	ask := func(qs ...proto.Question) proto.Interaction {
		return proto.Interaction{Kind: proto.IxQuestion, ToolName: "AskUserQuestion", Questions: qs}
	}
	const count = `cd ./dist && F=(${(f)"$(grep -oE '(src|href)="\./assets/[^"]+\.js"' index.html | sed -E 's/.*="\.\///; s/"$//' | sort -u)"}); echo "${#F[@]} files"; for k in alpha_name beta_name gamma_name delta_name epsilon_name; do echo "$k: $(cat "${F[@]}" | grep -o "$k" | wc -l | xargs)"; done`
	env := question("示例一：先发哪个环境？", "预览", "正式")
	platform := question("示例二：哪些平台要一起发？", "手机", "手表", "电脑")
	tell := question("示例三：发完通知谁？", "测试组", "设计组")
	fixes := questionDesc("示例清单里哪些现在就做？",
		proto.QuestionOption{Label: "甲 低风险（推荐）", Description: "示例说明一：只改服务端的推送频率，界面不变。"},
		proto.QuestionOption{Label: "乙 动画降耗", Description: "示例说明二：减弱动态效果时停掉转圈。"},
		proto.QuestionOption{Label: "丙 中等风险", Description: "示例说明三：会话列表改成增量协议，要多测几轮。"},
		proto.QuestionOption{Label: "丁 顺手修扫描", Description: "示例说明四：和耗电无关的小修。"})
	drain := questionDesc("示例排查找到了前 5 名，最大的是服务端每分钟推 25 次整张列表（约 105MB/小时，32% 和上一条一模一样），其次是「需要你」的脉冲圈和转圈动画（30fps，低电量模式也照跑）。下面哪些现在就做？",
		proto.QuestionOption{Label: "A+C+D 低风险（推荐）", Description: "A 服务端不发没变的整表；C App 小修（预热、流式合并到 ≤5 次/秒）；D 非「需要你」的变化至少隔 30–60 秒。界面不变。"},
		proto.QuestionOption{Label: "B 动画降耗", Description: "脉冲圈和转圈：遇到「减弱动态效果」或低电量模式时停掉，平时降帧率或改用系统动画。会改现有界面的动效，所以要你同意。"},
		proto.QuestionOption{Label: "E+F 中等风险", Description: "E 后台同步最近 40 个会话时节流；F 会话列表改成增量协议，只发变了的会话。收益大，但动协议，要多测几轮。"},
		proto.QuestionOption{Label: "顺手修端口扫描", Description: "电脑上的端口扫描把 lsof 退出码 1 当成错误，每次都打日志。和耗电无关。"})
	native := bash("make deploy")
	native.Agent = "codex"
	for _, c := range []struct {
		name, screen string
		waits        []proto.Interaction
		want         bool
	}{
		{"nothing waits", "claude-2.1.322-danger-shell-120", nil, false},
		{"its command", "claude-2.1.322-danger-shell-120", []proto.Interaction{bash(count)}, false},
		{"its command on a narrow terminal", "claude-2.1.322-danger-shell-57", []proto.Interaction{bash(count)}, false},
		{"its command among others", "claude-2.1.322-danger-shell-120", []proto.Interaction{bash("make deploy"), bash(count)}, false},
		{"another command", "claude-2.1.322-danger-shell-120", []proto.Interaction{bash("make deploy")}, true},
		{"the start of its command", "claude-2.1.322-danger-shell-120", []proto.Interaction{bash(count[:60])}, true},
		{"an edit", "claude-2.1.322-danger-shell-120", []proto.Interaction{{Kind: proto.IxPermission, ToolName: "Edit", ToolInput: json.RawMessage(`{"file_path":"a.go"}`)}}, true},
		{"an app-server's approval", "claude-2.1.322-danger-shell-120", []proto.Interaction{native}, false},
		{"a question", "claude-2.1.322-danger-shell-120", []proto.Interaction{ask(env)}, true},
		{"its question", "claude-2.1.316-multiselect-100", []proto.Interaction{ask(fixes)}, false},
		{"its question on a narrow terminal", "claude-2.1.316-multiselect-checked-56", []proto.Interaction{ask(drain)}, false},
		{"its question with text typed in", "claude-2.1.316-multiselect-typed-100", []proto.Interaction{ask(fixes)}, false},
		{"one of several questions, maybe answered already", "claude-2.1.316-questions-multi-last-100", []proto.Interaction{ask(env, platform, tell)}, true},
		{"the same question, other choices", "claude-2.1.316-questions-single-100", []proto.Interaction{ask(question("示例一：先发哪个环境？", "预览", "灰度"))}, true},
		{"the same question, fewer choices", "claude-2.1.316-questions-single-100", []proto.Interaction{ask(question("示例一：先发哪个环境？", "预览"))}, true},
		{"a longer question", "claude-2.1.316-questions-single-100", []proto.Interaction{ask(question("示例一：先发哪个环境？再说一遍", "预览", "正式"))}, true},
		{"a command", "claude-2.1.316-questions-single-100", []proto.Interaction{bash("make deploy")}, true},
		{"its review page", "claude-2.1.316-questions-review-100", []proto.Interaction{ask(platform)}, false},
		{"the review page of several questions", "claude-2.1.316-questions-review-100", []proto.Interaction{ask(env, platform, tell)}, true},
		{"another review page", "claude-2.1.316-questions-review-100", []proto.Interaction{ask(fixes)}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var asks ActiveAsks
			for _, ix := range c.waits {
				ix.SessionID = "s1"
				asks.Enter(t.Context(), ix)
			}
			if got := asks.Replaced("s1", dialog(c.screen)); got != c.want {
				t.Fatalf("Replaced = %v", got)
			}
			if asks.Replaced("s2", dialog(c.screen)) || asks.Replaced("s1", nil) {
				t.Fatal("another session, or no dialog at all")
			}
		})
	}
	// White space that changes what a command does tells two commands apart.
	shell, err := os.ReadFile("../../screen/testdata/claude-2.1.322-danger-shell-120.txt")
	if err != nil {
		t.Fatal(err)
	}
	head, rest, _ := strings.Cut(string(shell), " │ cd ./dist")
	_, tail, _ := strings.Cut(rest, "xargs)\"; done\n")
	for _, c := range []struct {
		rows, waits string
		want        bool
	}{
		{"rm -r f/", "rm -r f/", false},
		{"rm -r f/", "rm -rf /", true},
		{"rm a\n │ b", "rm a\nb", false},
		{"rm a\n │ b", "rm a b", true},
		{"rm a b", "rm a\nb", true},
		{"echo 'a  b'", "echo 'a b'", true},
	} {
		var asks ActiveAsks
		ix := bash(c.waits)
		ix.SessionID = "s1"
		asks.Enter(t.Context(), ix)
		d := screen.ParseDialog(head + " │ " + c.rows + "\n" + tail)
		if d == nil || d.Command == "" {
			t.Fatalf("%q shows no command: %+v", c.rows, d)
		}
		if got := asks.Replaced("s1", d); got != c.want {
			t.Errorf("shows %q, %q waits: Replaced = %v", d.Command, c.waits, got)
		}
	}
	// An ask that was given up or answered says nothing any more.
	var asks ActiveAsks
	ctx, giveUp := context.WithCancel(t.Context())
	other := bash(strings.Repeat("x", 3))
	other.SessionID = "s1"
	asks.Enter(ctx, other)
	giveUp()
	_, leave := asks.Enter(t.Context(), other)
	leave()
	if asks.Replaced("s1", dialog("claude-2.1.322-danger-shell-120")) {
		t.Fatal("an ask that is over still counts")
	}
}

// The waited option must equal the option the screen shows as a whole: a prefix
// ("Run" vs "Run anyway") or a description the narrow pane cut off is another
// question, so the answer is refused (#48436 follow-up).
func TestAsksQuestionComparesTheWholeOption(t *testing.T) {
	screenDialog := func(options ...screen.Option) *screen.Dialog {
		return &screen.Dialog{Question: "Pick one.", Options: options}
	}
	waited := func(options ...proto.QuestionOption) proto.Question {
		return proto.Question{Question: "Pick one.", Options: options}
	}

	if asksQuestion(screenDialog(screen.Option{Label: "Run anyway"}), waited(proto.QuestionOption{Label: "Run"})) {
		t.Fatal("a prefix label matched a longer option")
	}
	if asksQuestion(
		screenDialog(screen.Option{Label: "Run", Detail: "this is a long explanation the pane cut"}),
		waited(proto.QuestionOption{Label: "Run", Description: "this is a long explanation the pane cut off before the end"}),
	) {
		t.Fatal("a truncated option description matched the whole one")
	}
	if !asksQuestion(
		screenDialog(screen.Option{Label: "Run", Detail: "run the command"}),
		waited(proto.QuestionOption{Label: "Run", Description: "run the command"}),
	) {
		t.Fatal("the same name and description did not match")
	}
	if !asksQuestion(
		screenDialog(screen.Option{Label: "Run"}),
		waited(proto.QuestionOption{Label: "Run"}),
	) {
		t.Fatal("the same label without a description did not match")
	}
	// Through ActiveAsks.Replaced: the prefix collision is a replaced question.
	var asks ActiveAsks
	ix := proto.Interaction{Kind: proto.IxQuestion, ToolName: "AskUserQuestion", Questions: []proto.Question{waited(proto.QuestionOption{Label: "Run"})}}
	ix.SessionID = "s1"
	asks.Enter(t.Context(), ix)
	if !asks.Replaced("s1", screenDialog(screen.Option{Label: "Run anyway"})) {
		t.Fatal("Replaced did not treat the longer option as another question")
	}
}
