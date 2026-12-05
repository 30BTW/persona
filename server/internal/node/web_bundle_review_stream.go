package node

import (
	"bytes"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"

	"github.com/nwverse/persona/server/internal/extwire"
)

// Codex exec emits one JSON line for each tool, message and turn event. Only
// text and reasoning items are allowed in this run, including items that
// began but never completed.
func decodeCodexWebBundleReview(raw []byte) extwire.WebBundleReviewResult {
	incomplete := extwire.IncompleteWebBundleReview
	var thread, turn, complete bool
	var answer string
	for line := range bytes.SplitSeq(bytes.TrimSpace(raw), []byte{'\n'}) {
		var e struct {
			Type string `json:"type"`
			Item struct {
				Type    string `json:"type"`
				Text    string `json:"text"`
				Phase   string `json:"phase"`
				Message string `json:"message"`
			} `json:"item"`
		}
		if complete || jsonv2.Unmarshal(line, &e) != nil {
			return incomplete(extwire.ReviewTruncated)
		}
		switch e.Type {
		case "thread.started":
			if thread {
				return incomplete(extwire.ReviewTruncated)
			}
			thread = true
		case "turn.started":
			if !thread || turn {
				return incomplete(extwire.ReviewTruncated)
			}
			turn = true
		case "item.started", "item.updated", "item.completed":
			switch e.Item.Type {
			case "error":
				if codexReviewIsolationError(e.Item.Message) {
					return incomplete(extwire.ReviewIsolation)
				}
				continue
			case "reasoning":
			case "agent_message":
				if e.Type == "item.completed" && e.Item.Phase != "commentary" {
					answer = e.Item.Text
				}
			default:
				return incomplete(extwire.ReviewIsolation)
			}
			if !turn {
				return incomplete(extwire.ReviewTruncated)
			}
		case "turn.completed":
			if !turn {
				return incomplete(extwire.ReviewTruncated)
			}
			complete = true
		case "error", "turn.failed":
			return incomplete(extwire.ReviewTruncated)
		default:
			return incomplete(extwire.ReviewIsolation)
		}
	}
	if !complete {
		return incomplete(extwire.ReviewTruncated)
	}
	return extwire.DecodeWebBundleReviewResult([]byte(answer))
}

// agy stream-json identifies the active agent and permission mode at init.
// Its tool list is the process-wide inventory. The isolated agent's config
// sets the allowlist, and any emitted tool or subagent step invalidates its verdict.
func decodeAgyWebBundleReview(raw []byte) extwire.WebBundleReviewResult {
	incomplete := extwire.IncompleteWebBundleReview
	var isolated, complete bool
	var answer string
	for line := range bytes.SplitSeq(bytes.TrimSpace(raw), []byte{'\n'}) {
		var e struct {
			Event string `json:"event"`
			Init  struct {
				Agent          string `json:"agent"`
				PermissionMode string `json:"permission_mode"`
			} `json:"init"`
			Step struct {
				Type     string         `json:"step_type"`
				Tool     string         `json:"tool_name"`
				ToolInfo jsontext.Value `json:"tool_info"`
				Subagent jsontext.Value `json:"subagent_info"`
			} `json:"step_update"`
			Result struct {
				Status     string `json:"status"`
				Response   string `json:"response"`
				StopReason string `json:"stop_reason"`
				StopAlt    string `json:"stopReason"`
				Finished   string `json:"finished_reason"`
				Turns      int    `json:"num_turns"`
				Error      string `json:"error"`
			} `json:"result"`
		}
		if complete || jsonv2.Unmarshal(line, &e) != nil {
			return incomplete(extwire.ReviewTruncated)
		}
		switch e.Event {
		case "init":
			if isolated || e.Init.Agent != agyModelRunAgentName || e.Init.PermissionMode != "strict" {
				return incomplete(extwire.ReviewIsolation)
			}
			isolated = true
		case "step_update":
			if !isolated || e.Step.Type == "tool" || e.Step.Type == "subagent" || e.Step.Tool != "" || e.Step.ToolInfo != nil || e.Step.Subagent != nil {
				return incomplete(extwire.ReviewIsolation)
			}
		case "result":
			if !isolated {
				return incomplete(extwire.ReviewIsolation)
			}
			if e.Result.Status != "SUCCESS" || e.Result.Turns != 1 || e.Result.Error != "" ||
				bundleAgyStoppedEarly(e.Result.StopReason) || bundleAgyStoppedEarly(e.Result.StopAlt) || bundleAgyStoppedEarly(e.Result.Finished) {
				return incomplete(extwire.ReviewTruncated)
			}
			answer, complete = e.Result.Response, true
		default:
			return incomplete(extwire.ReviewIsolation)
		}
	}
	if !complete {
		return incomplete(extwire.ReviewTruncated)
	}
	return extwire.DecodeWebBundleReviewResult([]byte(answer))
}

func bundleAgyStoppedEarly(reason string) bool {
	return reason == "max_tokens" || reason == "refusal" || reason == "error"
}
