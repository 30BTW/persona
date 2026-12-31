package book

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

// TestTodoRowJSONGolden pins the wire JSON of the todo row and its supervision ledger. Unexported fields stay
// invisible even when populated; fields kept for the root owner are exported with json:"-".
func TestTodoRowJSONGolden(t *testing.T) {
	fixed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	row := populateTodoForJSON(t, fixed)
	got, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != todoRowGoldenJSON {
		t.Fatalf("todo JSON changed:\n got: %s\nwant: %s", got, todoRowGoldenJSON)
	}
	for _, key := range []string{
		"directCancel", "hasDismissedAgents", "directionStored", "stageVerified", "planPending",
		"runtimeAt", "runtimeObservedWait", "imageData", "mergeTrain", "historyHeader",
		"decisionAskKey", "hasDoneWhen", "decisionImages", "resumeInvalidatedAt", "transferID",
	} {
		if bytes.Contains(got, []byte(`"`+key+`"`)) {
			t.Fatalf("internal field %q leaked into JSON: %s", key, got)
		}
	}

	zero, err := json.Marshal(Todo{})
	if err != nil {
		t.Fatal(err)
	}
	if string(zero) != todoZeroGoldenJSON {
		t.Fatalf("zero todo JSON changed:\n got: %s\nwant: %s", zero, todoZeroGoldenJSON)
	}
}

func populateTodoForJSON(t *testing.T, at time.Time) *Todo {
	t.Helper()
	row := &Todo{}
	populateJSONValue(reflect.ValueOf(row).Elem(), at, map[reflect.Type]int{})
	// Internal fields are set explicitly to prove they never marshal.
	row.DirectCancel = true
	row.HasDismissedAgents = true
	row.DirectionStored = true
	row.StageVerified = true
	row.PlanPending = true
	row.RuntimeAt = at
	row.RuntimeObservedWait = true
	row.HistoryHeader = true
	row.ImageData = map[string][]byte{"img": []byte("bytes")}
	if row.Supervision != nil {
		row.Supervision.DecisionAskKey = "secret-key"
		row.Supervision.HasDoneWhen = true
		if row.Supervision.Investigation != nil {
			// The embedded investigationFinding type was unexported in the root package, so the
			// pre-move fixture left its promoted fields zero; keep the golden byte-identical.
			for i := range row.Supervision.Investigation.Items {
				row.Supervision.Investigation.Items[i].InvestigationFinding = InvestigationFinding{}
			}
		}
	}
	return row
}

// populateJSONValue fills every settable exported field with a non-zero value so omitempty tags do not hide a
// field's JSON shape. It recurses at most a few levels and never follows a type already on the path.
func populateJSONValue(v reflect.Value, at time.Time, depth map[reflect.Type]int) {
	if !v.IsValid() || depth[v.Type()] > 3 {
		return
	}
	switch v.Kind() {
	case reflect.Ptr:
		if v.IsNil() {
			v.Set(reflect.New(v.Type().Elem()))
		}
		populateJSONValue(v.Elem(), at, depth)
	case reflect.Struct:
		if v.Type() == reflect.TypeOf(time.Time{}) {
			v.Set(reflect.ValueOf(at))
			return
		}
		depth[v.Type()]++
		defer func() { depth[v.Type()]-- }()
		for i := 0; i < v.NumField(); i++ {
			f := v.Field(i)
			if !f.CanSet() {
				continue
			}
			populateJSONValue(f, at, depth)
		}
	case reflect.Slice:
		if v.IsNil() {
			elem := reflect.New(v.Type().Elem()).Elem()
			populateJSONValue(elem, at, depth)
			v.Set(reflect.Append(v, elem))
		}
	case reflect.Map:
		if v.IsNil() {
			v.Set(reflect.MakeMapWithSize(v.Type(), 1))
			key := reflect.New(v.Type().Key()).Elem()
			val := reflect.New(v.Type().Elem()).Elem()
			populateJSONValue(key, at, depth)
			populateJSONValue(val, at, depth)
			if key.IsValid() && val.IsValid() {
				v.SetMapIndex(key, val)
			}
		}
	case reflect.String:
		if v.Len() == 0 {
			v.SetString("x")
		}
	case reflect.Bool:
		if !v.Bool() {
			v.SetBool(true)
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if v.Int() == 0 {
			v.SetInt(1)
		}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if v.Uint() == 0 {
			v.SetUint(1)
		}
	case reflect.Float32, reflect.Float64:
		if v.Float() == 0 {
			v.SetFloat(1.5)
		}
	}
}

const todoRowGoldenJSON = `{"category_id":"x","category_source":"x","goal_review":{"text":"x","checked":true,"met":true,"evidence":"x","artifacts":[{"kind":"x","url":"x","path":"x","machine_id":"x","label":"x","head_oid":"x","build":"x","current_build":"x","stale":true,"current_head_oid":"x","observed_state":"x","observed_at":"x","version_changed_at":"x"}]},"id":"x","title":"x","notes":"x","done_at":"2026-01-02T03:04:05Z","created_at":"2026-01-02T03:04:05Z","updated_at":"2026-01-02T03:04:05Z","origin":"x","plan_id":"x","start_error":"x","done_by":"x","done_reason":"x","reopened_at":"2026-01-02T03:04:05Z","cancelled_at":"2026-01-02T03:04:05Z","cancelled_reason":"x","spaces":[{"machine_id":"x","space":"x","linked_at":"2026-01-02T03:04:05Z"}],"agents":[{"machine_id":"x","session_id":"x","linked_at":"2026-01-02T03:04:05Z","released_at":"2026-01-02T03:04:05Z","title":"x","cwd":"x","agent":"x","start_error":"x","source":"x","via":"x","dismissed_at":"2026-01-02T03:04:05Z"}],"quiet":true,"supervision":{"acceptance_recheck":{"reason":"x","requested_at":"2026-01-02T03:04:05Z","queued":true},"supervisor":"x","supervisor_source":"x","done_when":["x"],"criteria":[{"evidence_at":"2026-01-02T03:04:05Z","return_reason":"x","return_pending":true,"artifacts":[{"kind":"x","url":"x","path":"x","machine_id":"x","label":"x","head_oid":"x","build":"x","current_build":"x","stale":true,"current_head_oid":"x","observed_state":"x","observed_at":"x","version_changed_at":"x"}],"criterion":"x","state":"x","evidence":"x","at":"2026-01-02T03:04:05Z","by":"x"}],"expect_minutes":1,"state":"x","parked":{"watch_stopped":true,"watch_observation":{"baseline":"x","checked_at":"2026-01-02T03:04:05Z","result":{"exit_code":1,"reason":"x","output_hash":"x","summary":"x","matched":true},"failure":{"code":"x","message":"x"},"failures":1,"failure_told":true,"failure_terminal":true,"hit":true,"hit_at":"2026-01-02T03:04:05Z","last_change_at":"2026-01-02T03:04:05Z","offline_since":"2026-01-02T03:04:05Z"},"reason":"x","until":"2026-01-02T03:04:05Z","waiting_on":"x","count":1,"evidence":{"kind":"x","watch":{"machine":"x","command":"x","interval_s":1,"timeout_s":1,"trigger":"x","exit_code":1,"match":"x","match_any":["x"],"match_regex":"x","risk":"x","max_wait_s":1,"stall_after_s":1},"target":"x","url":"x","wake":"x","next_actor":"x","watch_fallback":"x","interaction_id":"x","deploy_contains":{"environment":"x","repository":"x","commit":"x"},"pr_event":"x","contact":{"channel":"x","url":"x","sender":"x","sent_at":"2026-01-02T03:04:05Z","request":"x","status":"x"},"ready":true,"recorded_by":"x","reply":{"source":"x","brand":"x","app_id":"x","account_open_id":"x","person_open_id":"x","chat_id":"x","thread_id":"x","request_message_id":"x"},"wake_on":{"source":"x","chat":"x","thread":"x","from":["x"],"name":"x","direct":true,"since":"2026-01-02T03:04:05Z","seen":["x"],"woke":{"at":"2026-01-02T03:04:05Z","ids":["x"],"text":"x"}}},"handoff":{"todo_id":"x","title":"x","check":"x"}},"round":1,"stalled_rework_rounds":1,"reviews":[{"depth":"x","rework_delivery":{"attempt":"x","state":"x","machine":"x","session":"x","reason":"x"},"decision_key":"x","wait_reading":{"kind":"x","target":"x","reported_blocker":true,"blocker":"x","criteria":["x"],"artifacts":["x"],"count":1},"at":"2026-01-02T03:04:05Z","verdict":"x","by":"x","round":1,"rework_kind":"x","quality_defect":true,"stalled_rework_rounds":1,"checks":[{"artifacts":[{"kind":"x","url":"x","path":"x","machine_id":"x","label":"x","head_oid":"x","build":"x","current_build":"x","stale":true,"current_head_oid":"x","observed_state":"x","observed_at":"x","version_changed_at":"x"}],"criterion":"x","index":1,"met":true,"evidence":"x"}],"note":"x","user_check":true,"links":[{"label":"x","url":"x","kind":"x"}],"link":"x","cannot":true,"verified_delivery":{"gate":"x","external_deploy":true,"delivery_pr_waived":true,"repo_revision":1,"stage":{"pr":"x","prs":["x"]},"completion_mode":"x","delivery_snapshot":true,"delivery_prs":["x"],"delivery_issues":["x"],"pr_heads":{"x":"x"},"owner_attestation":{"decision_id":"x","ask_id":"x","option_label":"x","why_owner":"x","completion_mode":"x","gate":"x","delivery_prs":["x"],"delivery_issues":["x"],"pr_heads":{"x":"x"},"repo_revision":1,"attested_at":"2026-01-02T03:04:05Z"}},"delivery_recheck":{"key":"x","at":"2026-01-02T03:04:05Z","reason":"x","delivery":{"gate":"x","external_deploy":true,"delivery_pr_waived":true,"repo_revision":1,"stage":{"pr":"x","prs":["x"]},"completion_mode":"x","delivery_snapshot":true,"delivery_prs":["x"],"delivery_issues":["x"],"pr_heads":{"x":"x"},"owner_attestation":{"decision_id":"x","ask_id":"x","option_label":"x","why_owner":"x","completion_mode":"x","gate":"x","delivery_prs":["x"],"delivery_issues":["x"],"pr_heads":{"x":"x"},"repo_revision":1,"attested_at":"2026-01-02T03:04:05Z"}},"queued_at":"2026-01-02T03:04:05Z"},"delivery_verification":{"schema_version":1,"checked_at":"2026-01-02T03:04:05Z","binding":"x","checks":[{"kind":"x","status":"x","reason":"x","summary":"x","subject":"x","repository":"x","url":"x","source":"x","pr_state":"x","gate_state":"x","claim":"x","commit":"x","full_sha":"x","head_sha":"x","merge_commit":"x","output":"x","observed_at":"2026-01-02T03:04:05Z"}]},"unconfirmed_owner_instructions":1,"deferred_scope":"x","follow_up_todo_id":"x","follow_up_mode":"x","auto_review_disposition":{"kind":"x","reason":"x","owner_decision_id":"x","follow_up_todo_id":"x","covered_by_todo_id":"x","review_id":"x","review_state":"x","review_outcome":"x","review_round":1,"task_round":1},"why_owner":"x","headline":"x","reason":"x","evidence_detail":"x","visual_evidence":{"screenshots":[{"label":"x","caption":"x","img_key":"x","path":"x","machine_id":"x","preview_url":"x","upload_error":"x","todo_image":"x","evidence_id":"x"}],"metrics":[{"metric":"x","before":"x","after":"x","delta":"x","status":"x"}],"links":[{"label":"x","url":"x","kind":"x"}]},"recommend":"x","options":[{"id":"x","label":"x","leads_to":"x","grants_execute":true,"execution_permission":{"revision":"x","role_handle":"x","machine":"x","agent":"x","launcher":"x","host":"x","mode":"x","source":"x","allowed_modes":["x"],"reason":"x","unverified_cause":"x","workspace":"x","role_label":"x"},"drops_findings":["x"],"finding_drop_notice":"x","attests_delivery":true}],"cost_of_waiting":"x","can_wait":true,"park_delay":{"reason":"x","until":"2026-01-02T03:04:05Z","waiting_on":"x","evidence":{"kind":"x","watch":{"machine":"x","command":"x","interval_s":1,"timeout_s":1,"trigger":"x","exit_code":1,"match":"x","match_any":["x"],"match_regex":"x","risk":"x","max_wait_s":1,"stall_after_s":1},"target":"x","url":"x","wake":"x","next_actor":"x","watch_fallback":"x","interaction_id":"x","deploy_contains":{"environment":"x","repository":"x","commit":"x"},"pr_event":"x","contact":{"channel":"x","url":"x","sender":"x","sent_at":"2026-01-02T03:04:05Z","request":"x","status":"x"},"ready":true,"recorded_by":"x","reply":{"source":"x","brand":"x","app_id":"x","account_open_id":"x","person_open_id":"x","chat_id":"x","thread_id":"x","request_message_id":"x"},"wake_on":{"source":"x","chat":"x","thread":"x","from":["x"],"name":"x","direct":true,"since":"2026-01-02T03:04:05Z","seen":["x"],"woke":{"at":"2026-01-02T03:04:05Z","ids":["x"],"text":"x"}}},"supervisor":"x","choice":"x","consumed_at":"2026-01-02T03:04:05Z","did_park":true},"deadline":"2026-01-02T03:04:05Z","reversible":true,"until":"2026-01-02T03:04:05Z","waiting_on":"x","parks":1,"due_at":"2026-01-02T03:04:05Z","due_resends":1,"due_delivered_at":"2026-01-02T03:04:05Z","watch_stopped":true,"watch_observation":{"baseline":"x","checked_at":"2026-01-02T03:04:05Z","result":{"exit_code":1,"reason":"x","output_hash":"x","summary":"x","matched":true},"failure":{"code":"x","message":"x"},"failures":1,"failure_told":true,"failure_terminal":true,"hit":true,"hit_at":"2026-01-02T03:04:05Z","last_change_at":"2026-01-02T03:04:05Z","offline_since":"2026-01-02T03:04:05Z"},"deploy_observation":{"running_commit":"x","running_version":"x","checked_at":"2026-01-02T03:04:05Z","pending_since":"2026-01-02T03:04:05Z"},"park_ended_at":"2026-01-02T03:04:05Z","park_restored_at":"2026-01-02T03:04:05Z","evidence":{"kind":"x","watch":{"machine":"x","command":"x","interval_s":1,"timeout_s":1,"trigger":"x","exit_code":1,"match":"x","match_any":["x"],"match_regex":"x","risk":"x","max_wait_s":1,"stall_after_s":1},"target":"x","url":"x","wake":"x","next_actor":"x","watch_fallback":"x","interaction_id":"x","deploy_contains":{"environment":"x","repository":"x","commit":"x"},"pr_event":"x","contact":{"channel":"x","url":"x","sender":"x","sent_at":"2026-01-02T03:04:05Z","request":"x","status":"x"},"ready":true,"recorded_by":"x","reply":{"source":"x","brand":"x","app_id":"x","account_open_id":"x","person_open_id":"x","chat_id":"x","thread_id":"x","request_message_id":"x"},"wake_on":{"source":"x","chat":"x","thread":"x","from":["x"],"name":"x","direct":true,"since":"2026-01-02T03:04:05Z","seen":["x"],"woke":{"at":"2026-01-02T03:04:05Z","ids":["x"],"text":"x"}}},"agent_wait":{"background_task":"x","id":"x","machine":"x","session":"x","previous_kind":"x","previous_on":"x","outcome":"x","failure":"x","wake_sent_at":"2026-01-02T03:04:05Z","next_attempt_at":"2026-01-02T03:04:05Z","last_error":"x","fallback":true,"refusal_pending":true,"dialog_notified":true,"notify_supervisor":true},"automatic":{"dependency":"x","turn":"x","count":1,"first_at":"2026-01-02T03:04:05Z","summary_day":"x","summary_to":"x"},"reply":{"watch":{"source":"x","brand":"x","app_id":"x","account_open_id":"x","person_open_id":"x","chat_id":"x","thread_id":"x","request_message_id":"x"},"request":{"id":"x","sender_id":"x","sender_type":"x","id_type":"x","app_id":"x","chat_id":"x","thread_id":"x","url":"x","at":"2026-01-02T03:04:05Z","before":"2026-01-02T03:04:05Z"},"reply":{"id":"x","sender_id":"x","sender_type":"x","id_type":"x","app_id":"x","chat_id":"x","thread_id":"x","url":"x","at":"2026-01-02T03:04:05Z","before":"2026-01-02T03:04:05Z"},"checked_at":"2026-01-02T03:04:05Z"},"external_pr":{"url":"x","state":"x","checked_at":"2026-01-02T03:04:05Z","head_oid":"x","conflicts":true,"review":{"state":"x","id":1,"submitted_at":"2026-01-02T03:04:05Z"},"delivers":true,"ready_since":"2026-01-02T03:04:05Z","current_head_reviewed":true,"pending_since":"2026-01-02T03:04:05Z"},"external_issue":{"url":"x","state":"x","checked_at":"2026-01-02T03:04:05Z"},"decided":"x","decided_told":"2026-01-02T03:04:05Z","restate_at":"2026-01-02T03:04:05Z","recheck_at":"2026-01-02T03:04:05Z","owner_response":"x","owner_response_at":"2026-01-02T03:04:05Z","hold_released":true,"handoff":{"id":"x","target":{"todo_id":"x","title":"x","check":"x"},"head":"x","artifact_ref":"x","stage":"x","summary":"x","deliverables":["x"],"open_risks":["x"],"round":1,"machine":"x","session":"x","result":"x","detail":"x","told_at":"2026-01-02T03:04:05Z"},"superseded_reason":"x","outward_previous_state":"x","withdrew_needs_user":true}],"auto_review":{"id":"x","state":"x","work":"x","round":1,"judged":"x","machine_id":"x","cwd":"x","repo_root":"x","other_repos":["x"],"session_id":"x","worktree":"x","launcher":"x","model":"x","effort":"x","worker_launcher":"x","worker_model":"x","same_model_warning":true,"started_at":"2026-01-02T03:04:05Z","deadline_at":"2026-01-02T03:04:05Z","ended_at":"2026-01-02T03:04:05Z","outcome":"x","findings":"x","count":1,"blocking":1,"rework_round":1,"rework_started_at":"2026-01-02T03:04:05Z","rework_dispatched_at":"2026-01-02T03:04:05Z","rework_target_session":"x","rework_target_machine":"x","rework_attempt_seq":1,"rework_dispatch":{"pending_at":"2026-01-02T03:04:05Z","pending_session":"x","pending_machine":"x","turn_seen_at":"2026-01-02T03:04:05Z","turn_machine":"x","turn_session":"x","review_id":"x","review_round":1,"attempt_seq":1,"attempt_token":"x"},"escalation":{"started_at":"2026-01-02T03:04:05Z","review_id":"x","review_round":1,"prior_token":"x","turn_machine":"x","turn_session":"x","turn_seen_at":"2026-01-02T03:04:05Z"},"turns":1,"tool_calls":1,"dedup_joined":true,"error":"x"},"auto_review_running":true,"waits":{"work":"2026-01-02T03:04:05Z","at":"2026-01-02T03:04:05Z","reason":"x","push_pending":true,"notified_at":"2026-01-02T03:04:05Z","cardless_told_at":"2026-01-02T03:04:05Z","interaction_id":"x"},"pending_since":"2026-01-02T03:04:05Z","followed_up_at":"2026-01-02T03:04:05Z","cardless_told_at":"2026-01-02T03:04:05Z","resumed_at":"2026-01-02T03:04:05Z","quiet_until":"2026-01-02T03:04:05Z","quiet_since":"2026-01-02T03:04:05Z","updated_at":"2026-01-02T03:04:05Z","progress":{"evidence":["x"],"kind":"x","step":1,"steps":1,"text":"x","line":"x","detail":"x","at":"2026-01-02T03:04:05Z"},"investigation_findings":{"version":1,"confirmed":1,"round":1,"stale":true,"required":true,"supervisor_recorded":true,"channel_unavailable_reason":"x","reported_at":"2026-01-02T03:04:05Z","user_check_restart_at":"2026-01-02T03:04:05Z","worker":{"machine_id":"x","session_id":"x"},"items":[{"id":"","summary":"","next":"","source":"","disposition":{"id":"x","follow_up_todo_id":"x","follow_up_todo_ids":["x"],"wait_target":"x","done_evidence":"x","owner_drop_decision_id":"x","needs_user_todo_id":"x","done_scoped":true},"reported_at":"2026-01-02T03:04:05Z","binding_version":1,"owner_abandoned_follow_ups":{"x":{"id":"x","todo_id":"x","question":"x","choice":"x","reason":"x","source":"x","source_machine":"x","source_session":"x","source_message":"x","ask_id":"x","drops_findings":["x"],"grants_execute":true,"execution_mode":"x","execution_source":"x","execution_role_id":"x","execution_launcher":"x","execution_host":"x","execution_agent":"x","execution_workspace":"x","supersedes_id":"x","superseded_by":"x","created_at":"2026-01-02T03:04:05Z"}},"deleted_abandoned_follow_ups":{"x":"x"}}],"closeout_rejections":{"count":0,"last_at":"0001-01-01T00:00:00Z"}}},"role_pipeline":{"state":"x","effective_state":"x","revision":1,"current":1,"total":1,"rework_rounds":1,"max_rework_rounds":1,"stages":[{"id":"x","kind":"x","role":"x","runtime":"x","done":true,"current":true,"sent_back":true,"verify_seats":[{"role":"x","state":"x"}]}],"last_head":"x","last_artifact":"x","last_finding":"x","last_swap":{"from_role":"x","to_role":"x"},"updated_at":"2026-01-02T03:04:05Z","visible_in_dock":true,"attention_state":"x","owner_action_required":true,"handler":{"kind":"x","role":"x","machine_id":"x","session_id":"x","retry_count":1,"max_retries":1,"next_attempt_at":"2026-01-02T03:04:05Z"},"human_reason":"x","suggested_actions":["x"],"technical_detail":"x"},"phase":"x","wait_state":{"waiting_on":"x","wait_target":{"kind":"x","ref":"x","summary":"x"},"reason":"x","until":"2026-01-02T03:04:05Z"},"stage":"x","pr_url":"x","pr_status":{"url":"x","title":"x","head_oid":"x","base_oid":"x","state":"x","draft":true,"own":true,"review":"x","changes_requested_at":"2026-01-02T03:04:05Z","merged_at":"2026-01-02T03:04:05Z","checks":"x","conflicts":true,"mergeable":true,"checked_at":"2026-01-02T03:04:05Z","failure_episode_at":"2026-01-02T03:04:05Z"},"other_prs":[{"url":"x","title":"x","head_oid":"x","base_oid":"x","state":"x","draft":true,"own":true,"review":"x","changes_requested_at":"2026-01-02T03:04:05Z","merged_at":"2026-01-02T03:04:05Z","checks":"x","conflicts":true,"mergeable":true,"checked_at":"2026-01-02T03:04:05Z","failure_episode_at":"2026-01-02T03:04:05Z"}],"stage_kind":"x","stage_done":true,"delivery":{"state":"x","gate":"x","unblock":"x","at":"2026-01-02T03:04:05Z","supervisor_told":"2026-01-02T03:04:05Z"},"check":{"verdict":"x","reason":"x","at":"2026-01-02T03:04:05Z","work_since":"2026-01-02T03:04:05Z","delivery_verification":{"schema_version":1,"checked_at":"2026-01-02T03:04:05Z","binding":"x","checks":[{"kind":"x","status":"x","reason":"x","summary":"x","subject":"x","repository":"x","url":"x","source":"x","pr_state":"x","gate_state":"x","claim":"x","commit":"x","full_sha":"x","head_sha":"x","merge_commit":"x","output":"x","observed_at":"2026-01-02T03:04:05Z"}]}},"result_report":{"id":"x","state":"x","can_send":true,"reason":"x","conversation":"x"},"thread":{"channel":"x","chat_id":"x","thread_id":"x","title":"x"},"source":{"channel":"x","chat_id":"x","message_id":"x","thread_id":"x","anchor":"x","handoff":"x","no_report":true,"reported_at":"x","report_text":"x","report_full_reply":true,"report_due_at":"x","attempts":1},"responsible":{"kind":"x","name":"x","machine_id":"x","session_id":"x"},"audience":"x","direction_id":"x","conversation_id":"x","resource_lock":"x","tool_env":{"x":"x"},"waiting_kind":"x","waiting_on":"x","split_from":"x","merged_into":"x","covered_by":"x","due_at":"2026-01-02T03:04:05Z","due_date":"x","remind_at":"2026-01-02T03:04:05Z","reminded_at":"2026-01-02T03:04:05Z","depth":"x","priority":"x","owner_requested":true,"owner_priority_override":true,"project":"x","kind":"x","seen_at":"2026-01-02T03:04:05Z","restored_at":"2026-01-02T03:04:05Z","someday_until":"2026-01-02T03:04:05Z","inbox_item":"x","part_of":"x","after":["x"],"require_accepted_after":true,"brief":{"work_mode":"x","completion_mode":"x","work_mode_declared":true,"id":"x","created_at":"2026-01-02T03:04:05Z","request":{"text":"x","truncated":true,"part":true,"at":"2026-01-02T03:04:05Z","conversation":"x","message_id":"x","channel":"x","channel_message_id":"x","via":["x"]},"started_by":"x","trigger":"x","trigger_title":"x","reason":"x","conversation":"x","goal":"x","done_when":["x"],"expect_minutes":1,"estimate_source":"x","estimate_evidence":{"minutes":1,"sample_count":1,"cohort":"x"},"out_of_bounds":["x"],"boundary_constraints":{"no_file_writes":true,"no_git_push_merge":true,"no_outward_send":true,"writable_roots":["x"],"denied_tools":["x"]},"distinct_from":[{"todo_id":"x","reason":"x"}],"repository_duplicate_warnings":["x"],"reconstructed":true,"handover":"x","log":[{"work_mode":"x","completion_mode":"x","work_mode_declared":true,"at":"2026-01-02T03:04:05Z","kind":"x","todo_id":"x","by":"x","change":"x","why":"x","title_from":"x","title_to":"x","done_when":["x"],"expect_minutes":1,"estimate_source":"x","estimate_evidence":{"minutes":1,"sample_count":1,"cohort":"x"},"source":"x","plan_id":"x","round_id":"x","actual_minutes":1,"added":["x"],"dropped":["x"],"approval":{"text":"x","truncated":true,"part":true,"at":"2026-01-02T03:04:05Z","conversation":"x","message_id":"x","channel":"x","channel_message_id":"x","via":["x"]},"decision_id":"x","scope_revision":"2026-01-02T03:04:05Z","entries":["x"],"sensitive_entries":["x"]}],"result":{"at":"2026-01-02T03:04:05Z","todo_id":"x","by":"x","verdict":"x","criteria":[{"criterion":"x","state":"x","evidence":"x","change":"x","changed_at":"2026-01-02T03:04:05Z"}],"also_done":["x"]},"criteria":["x"],"expect_minutes_now":1,"work_mode_now":"x","completion_mode_now":"x","estimate_source_now":"x","estimate_evidence_now":{"minutes":1,"sample_count":1,"cohort":"x"},"estimate_clock_at":"2026-01-02T03:04:05Z","estimate_due_at":"2026-01-02T03:04:05Z","estimate_due_told_at":"2026-01-02T03:04:05Z","actual_minutes":1,"completion_reported_at":"2026-01-02T03:04:05Z","clock_at":"2026-01-02T03:04:05Z","due_at":"2026-01-02T03:04:05Z","overdue_at":"2026-01-02T03:04:05Z"},"lineage":[{"todo_id":"x","title":"x","agent":"x","machine":"x","session_id":"x","started":"2026-01-02T03:04:05Z","ended":"2026-01-02T03:04:05Z","why":"x","continues":"x","superseded_by":"x","current":true}],"images":[{"id":"x","mime":"x","width":1,"height":1,"url":"x","name":"x","size":1}],"state_revision":1,"external_run":{"source":"x","run_id":"x","status":"x","summary":"x","url":"x","updated_at":"2026-01-02T03:04:05Z"},"lifecycle_state":"x","review_at":"2026-01-02T03:04:05Z","expires_at":"2026-01-02T03:04:05Z","last_reviewed_at":"2026-01-02T03:04:05Z","freshness":"x","freshness_reason":"x","freshness_checked_at":"2026-01-02T03:04:05Z"}`

const todoZeroGoldenJSON = `{"goal_review":null,"id":"","title":"","notes":"","done_at":null,"created_at":"0001-01-01T00:00:00Z","updated_at":"0001-01-01T00:00:00Z","spaces":null,"agents":null,"quiet":false}`
