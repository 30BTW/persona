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
	ask := func(qs ...proto.Question) proto.Interaction {
		return proto.Interaction{Kind: proto.IxQuestion, ToolName: "AskUserQuestion", Questions: qs}
	}
	const count = `cd ./dist && F=(${(f)"$(grep -oE '(src|href)="\./assets/[^"]+\.js"' index.html | sed -E 's/.*="\.\///; s/"$//' | sort -u)"}); echo "${#F[@]} files"; for k in alpha_name beta_name gamma_name delta_name epsilon_name; do echo "$k: $(cat "${F[@]}" | grep -o "$k" | wc -l | xargs)"; done`
	env := question("示例一：先发哪个环境？", "预览", "正式")
	platform := question("示例二：哪些平台要一起发？", "手机", "手表", "电脑")
	tell := question("示例三：发完通知谁？", "测试组", "设计组")
	fixes := question("示例清单里哪些现在就做？", "甲 低风险（推荐）", "乙 动画降耗", "丙 中等风险", "丁 顺手修扫描")
	drain := question("示例排查找到了前 5 名，最大的是服务端每分钟推 25 次整张列表（约 105MB/小时，32% 和上一条一模一样），其次是「需要你」的脉冲圈和转圈动画（30fps，低电量模式也照跑）。下面哪些现在就做？",
		"A+C+D 低风险（推荐）", "B 动画降耗", "E+F 中等风险", "顺手修端口扫描")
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
