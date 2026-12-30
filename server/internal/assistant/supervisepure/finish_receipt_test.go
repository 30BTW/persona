package supervisepure

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestFinishReceiptSilentCarriesClosingHint(t *testing.T) {
	raw, err := FinishReceipt("silent", "Checked the task.", "triage")
	if err != nil {
		t.Fatal(err)
	}
	var receipt map[string]string
	if err := json.Unmarshal([]byte(raw), &receipt); err != nil {
		t.Fatalf("receipt must stay a string-valued JSON object: %v", err)
	}
	if receipt["visibility"] != "silent" || receipt["summary"] != "Checked the task." || receipt["level"] != "triage" {
		t.Fatalf("receipt fields changed: %+v", receipt)
	}
	hint := receipt["hint"]
	if !strings.Contains(hint, "one short closing sentence") || !strings.Contains(hint, "empty") {
		t.Fatalf("silent receipt hint must require a non-empty closing sentence: %q", hint)
	}
	if !strings.Contains(hint, "same language") {
		t.Fatalf("hint must pin the closing sentence to the summary/conversation language: %q", hint)
	}
	if !strings.Contains(hint, "folded") || !strings.Contains(hint, "not pushed") {
		t.Fatalf("hint must state the closing line is folded and not pushed: %q", hint)
	}
}

func TestFinishReceiptUserHasNoHint(t *testing.T) {
	raw, err := FinishReceipt("user", "Stuck.", "user")
	if err != nil {
		t.Fatal(err)
	}
	var receipt map[string]string
	if err := json.Unmarshal([]byte(raw), &receipt); err != nil {
		t.Fatal(err)
	}
	if _, ok := receipt["hint"]; ok {
		t.Fatalf("user-visible receipt must stay the historical three-field shape: %s", raw)
	}
	if receipt["level"] != "user" {
		t.Fatalf("level = %q, want user", receipt["level"])
	}
}

func TestPromotedSilentFinishReceiptStaysVisible(t *testing.T) {
	raw, err := PromotedSilentFinishReceipt("Already notified the owner.")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, `"visibility":"silent"`) {
		t.Fatalf("promoted receipt must never emit visibility=silent: %s", raw)
	}
	var receipt map[string]any
	if err := json.Unmarshal([]byte(raw), &receipt); err != nil {
		t.Fatalf("unmarshal promoted receipt: %v", err)
	}
	if receipt["ok"] != true || receipt["noop"] != true || receipt["downgraded"] != true {
		t.Fatalf("expected ok/noop/downgraded=true, got %+v", receipt)
	}
	if receipt["visibility"] != "user" || receipt["level"] != "user" || receipt["requested_visibility"] != "silent" ||
		receipt["reason"] != "already_visible" || receipt["summary"] != "Already notified the owner." {
		t.Fatalf("unexpected promoted receipt fields: %+v", receipt)
	}
	if msg, _ := receipt["message"].(string); !strings.Contains(msg, "already visible") || !strings.Contains(msg, `visibility="user"`) {
		t.Fatalf("unexpected promoted receipt message: %q", msg)
	}
}

func TestBackgroundToolProgressFinishReceipts(t *testing.T) {
	silent, err := FinishReceipt("silent", "Checked.", "triage")
	if err != nil {
		t.Fatal(err)
	}
	user, err := FinishReceipt("user", "Please review.", "user")
	if err != nil {
		t.Fatal(err)
	}
	promoted, err := PromotedSilentFinishReceipt("Already visible.")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		result string
		want   bool
	}{
		{silent, true},
		{user, true},
		{promoted, false},
		{`{"visibility":"silent","ok":true,"error":"","noop":false,"downgraded":false}`, true},
		{`{"visibility":"user","summary":"noop","reason":"reviewed"}`, true},
		{`{"ok":true,"noop":true}`, false},
		{`{"visibility":"silent","noop":true}`, false},
		{`{"visibility":"user","downgraded":true}`, false},
		{`{"visibility":"user","reason":"already_visible"}`, false},
		{`{"visibility":"user","already_visible":true}`, false},
		{`{"visibility":"silent","ok":false}`, false},
		{`{"visibility":"user","error":"expired"}`, false},
		{`{"visibility":"user","error":" "}`, false},
		{`{"visibility":"user","error":null}`, false},
		{`{"visibility":"user","reason":null}`, false},
		{`{"visibility":"user","ok":"true"}`, false},
		{`{"visibility":"silent","noop":0}`, false},
		{`{"visibility":"silent","downgraded":"false"}`, false},
		{`{"visibility":"SILENT"}`, false},
		{`{"visibility":null}`, false},
		{`{"visibility":"user"} {}`, false},
		{`{"visibility":"user"`, false},
		{"", false}, {"null", false}, {"[]", false}, {"{}", false},
	} {
		if got := BackgroundToolProgress("supervision_finish", tc.result); got != tc.want {
			t.Errorf("progress(%q) = %v, want %v", tc.result, got, tc.want)
		}
	}
}

func TestBackgroundToolProgressProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		visibility := rapid.SampledFrom([]string{"user", "silent"}).Draw(t, "visibility")
		receipt := map[string]any{"visibility": visibility, "summary": rapid.String().Draw(t, "summary")}
		check := func(want bool) {
			raw, err := json.Marshal(receipt)
			if err != nil {
				t.Fatal(err)
			}
			if got := BackgroundToolProgress("supervision_finish", string(raw)); got != want {
				t.Fatalf("progress(%s) = %v, want %v", raw, got, want)
			}
		}
		check(true)
		flag := rapid.SampledFrom([]string{"ok", "noop", "downgraded", "already_visible", "error", "reason"}).Draw(t, "control")
		receipt[flag] = rapid.SampledFrom([]any{nil, 0, []string{}, map[string]int{}}).Draw(t, "invalid")
		check(false)
		delete(receipt, flag)
		ok := rapid.Bool().Draw(t, "ok")
		noop := rapid.Bool().Draw(t, "noop")
		downgraded := rapid.Bool().Draw(t, "downgraded")
		receipt["ok"], receipt["noop"], receipt["downgraded"] = ok, noop, downgraded
		check(ok && !noop && !downgraded)
	})
}

func TestBackgroundToolProgressOtherTools(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		result := rapid.String().Draw(t, "result")
		for _, tool := range []string{"task_review", "agent_send", "task_scope", "task_decided",
			"task_plan", "interaction_answer", "ask_escalate", "notify_user"} {
			if !BackgroundToolProgress(tool, result) {
				t.Fatalf("%s lost progress for %q", tool, result)
			}
		}
		for _, tool := range []string{"", "todo_get", "supervision_finish ", "SUPERVISION_FINISH"} {
			if BackgroundToolProgress(tool, `{"visibility":"user"}`) {
				t.Fatalf("%q credited", tool)
			}
		}
	})
}

func TestAttachFinishResultAndIsSilentFinishReceipt(t *testing.T) {
	silent, err := FinishReceipt("silent", "Approved git status.", "triage")
	if err != nil {
		t.Fatal(err)
	}
	merged, err := AttachFinishResult(silent, "Allowed; delivered.", nil)
	if err != nil {
		t.Fatal(err)
	}
	var asStrings map[string]string
	if err := json.Unmarshal([]byte(merged), &asStrings); err != nil {
		t.Fatalf("merged silent receipt must remain string-valued JSON: %v (%s)", err, merged)
	}
	if asStrings["result"] != "Allowed; delivered." || asStrings["visibility"] != "silent" || asStrings["summary"] != "Approved git status." || asStrings["hint"] != SilentFinishClosingHint {
		t.Fatalf("unexpected merged silent receipt: %+v", asStrings)
	}
	if !IsSilentFinishReceipt(merged) {
		t.Fatalf("expected merged silent receipt to satisfy IsSilentFinishReceipt: %s", merged)
	}

	promoted, err := PromotedSilentFinishReceipt("Already notified owner.")
	if err != nil {
		t.Fatal(err)
	}
	mergedPromoted, err := AttachFinishResult(promoted, "Allowed; delivered.", nil)
	if err != nil {
		t.Fatal(err)
	}
	if IsSilentFinishReceipt(mergedPromoted) {
		t.Fatalf("promoted receipt must not be silent: %s", mergedPromoted)
	}

	noop, err := FinishRefusal(false, false, false, false, false)
	if err != nil {
		t.Fatal(err)
	}
	mergedNoop, err := AttachFinishResult(noop, "Allowed; delivered.", nil)
	if err != nil {
		t.Fatal(err)
	}
	if IsSilentFinishReceipt(mergedNoop) {
		t.Fatalf("noop receipt must not be silent: %s", mergedNoop)
	}

	mergedErr, err := AttachFinishResult("", "Allowed; delivered.", errors.New("hold expired"))
	if err != nil {
		t.Fatal(err)
	}
	var errObj map[string]any
	if err := json.Unmarshal([]byte(mergedErr), &errObj); err != nil {
		t.Fatal(err)
	}
	if errObj["result"] != "Allowed; delivered." || errObj["ok"] != true || errObj["noop"] != true || errObj["finish_error"] != "hold expired" {
		t.Fatalf("unexpected finish_error receipt: %+v", errObj)
	}
	if _, hasVis := errObj["visibility"]; hasVis || IsSilentFinishReceipt(mergedErr) {
		t.Fatalf("finish_error receipt must stay fail-visible: %s", mergedErr)
	}
	if IsSilentFinishReceipt("Allowed; delivered.") {
		t.Fatalf("plain-text interaction_answer must not be silent")
	}
}

func TestParseFinishArgsAndRunWithSilentFinish(t *testing.T) {
	if vis, sum, err := ParseFinishArgs(json.RawMessage(`{"visibility":"silent","summary":"  ok  "}`)); err != nil || vis != "silent" || sum != "ok" {
		t.Fatalf("ParseFinishArgs valid: vis=%q sum=%q err=%v", vis, sum, err)
	}
	if _, _, err := ParseFinishArgs(json.RawMessage(`{"visibility":"other","summary":"ok"}`)); err == nil {
		t.Fatal("expected error for invalid visibility")
	}
	if _, _, err := ParseFinishArgs(json.RawMessage(`{"visibility":"silent","summary":""}`)); err == nil {
		t.Fatal("expected error for empty summary")
	}

	t.Run("oversized finish_summary fails before running primary tool", func(t *testing.T) {
		ran := false
		raw, _ := json.Marshal(map[string]any{"finish_silent": true, "finish_summary": strings.Repeat("a", 1001)})
		if _, err := RunWithSilentFinish(raw, func() (string, error) { ran = true; return "ok", nil }, func(json.RawMessage) (string, error) {
			t.Fatal("finish should not run")
			return "", nil
		}); err == nil || ran {
			t.Fatalf("expected error before run, ran=%v err=%v", ran, err)
		}
	})

	t.Run("failed primary tool never invokes finish", func(t *testing.T) {
		wantErr := errors.New("not found")
		_, err := RunWithSilentFinish(json.RawMessage(`{"finish_silent":true,"finish_summary":"x"}`),
			func() (string, error) { return "", wantErr },
			func(json.RawMessage) (string, error) { t.Fatal("finish must not run on error"); return "", nil })
		if !errors.Is(err, wantErr) {
			t.Fatalf("got %v, want %v", err, wantErr)
		}
	})

	t.Run("finish_silent omitted preserves plain output", func(t *testing.T) {
		out, err := RunWithSilentFinish(json.RawMessage(`{"reason":"routine"}`),
			func() (string, error) { return "Allowed; delivered.", nil },
			func(json.RawMessage) (string, error) { t.Fatal("finish must not run"); return "", nil })
		if err != nil || out != "Allowed; delivered." {
			t.Fatalf("got (%q, %v)", out, err)
		}
	})

	t.Run("summary falls back to reason then primary output", func(t *testing.T) {
		var gotSummary string
		out, err := RunWithSilentFinish(json.RawMessage(`{"finish_silent":true,"reason":"  Allowed check.  "}`),
			func() (string, error) { return "Allowed; delivered.", nil },
			func(f json.RawMessage) (string, error) {
				vis, sum, err := ParseFinishArgs(f)
				if err != nil || vis != "silent" {
					t.Fatalf("bad finish args %s: %v", f, err)
				}
				gotSummary = sum
				return FinishReceipt(vis, sum, "triage")
			})
		if err != nil || gotSummary != "Allowed check." || !IsSilentFinishReceipt(out) {
			t.Fatalf("reason fallback failed: summary=%q out=%q err=%v", gotSummary, out, err)
		}

		gotSummary = ""
		out, err = RunWithSilentFinish(json.RawMessage(`{"finish_silent":true}`),
			func() (string, error) { return "Allowed;\n  delivered.", nil },
			func(f json.RawMessage) (string, error) {
				vis, sum, err := ParseFinishArgs(f)
				if err != nil {
					return "", err
				}
				gotSummary = sum
				return FinishReceipt(vis, sum, "triage")
			})
		if err != nil || gotSummary != "Allowed; delivered." || !IsSilentFinishReceipt(out) {
			t.Fatalf("output fallback failed: summary=%q out=%q err=%v", gotSummary, out, err)
		}
	})

	t.Run("finish error keeps primary output as fail-visible noop", func(t *testing.T) {
		out, err := RunWithSilentFinish(json.RawMessage(`{"finish_silent":true,"finish_summary":"ok"}`),
			func() (string, error) { return "Allowed; delivered.", nil },
			func(json.RawMessage) (string, error) { return "", ErrFinishExpired })
		if err != nil || IsSilentFinishReceipt(out) || !strings.Contains(out, `"finish_error"`) || !strings.Contains(out, "Allowed; delivered.") {
			t.Fatalf("expected fail-visible finish_error receipt, got (%q, %v)", out, err)
		}
	})
}
