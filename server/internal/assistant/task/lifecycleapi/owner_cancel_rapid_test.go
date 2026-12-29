package lifecycleapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/lifecycleapi"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"pgregory.net/rapid"
)

func refOwnPersonFullDevice(hdr http.Header) bool {
	roles := 0
	roleFull := false
	persons := 0
	for k, vals := range hdr {
		switch {
		case strings.EqualFold(k, assistantwire.RoleHeader):
			for _, v := range vals {
				roles++
				if strings.TrimSpace(v) == "full" {
					roleFull = true
				}
			}
		case strings.EqualFold(k, assistantwire.PersonHeader):
			for _, v := range vals {
				if strings.TrimSpace(v) != "1" {
					return false
				}
				persons++
			}
		case strings.EqualFold(k, assistantwire.ExtensionHeader):
			for _, v := range vals {
				if strings.TrimSpace(v) != "" {
					return false
				}
			}
		}
	}
	return roles == 1 && roleFull && persons == 1
}

func TestOwnPersonFullDeviceAndDecisionCreateModelRapid(t *testing.T) {
	// Unconditional fixed scenario table always executes regardless of rapid.checks or -short.
	for _, tc := range []struct {
		name string
		hdr  http.Header
		want bool
	}{
		{
			name: "valid_owner_full_device",
			hdr:  http.Header{assistantwire.RoleHeader: {"full"}, assistantwire.PersonHeader: {"1"}},
			want: true,
		},
		{
			name: "duplicate_person_header",
			hdr:  http.Header{assistantwire.RoleHeader: {"full"}, assistantwire.PersonHeader: {"1", "1"}},
			want: false,
		},
		{
			name: "smuggled_extension_header",
			hdr:  http.Header{assistantwire.RoleHeader: {"full"}, assistantwire.PersonHeader: {"1"}, "x-persona-extension": {"ext-1"}},
			want: false,
		},
		{
			name: "missing_person_header",
			hdr:  http.Header{assistantwire.RoleHeader: {"full"}},
			want: false,
		},
		{
			name: "answer_only_role",
			hdr:  http.Header{assistantwire.RoleHeader: {"answer"}, assistantwire.PersonHeader: {"1"}},
			want: false,
		},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/decisions", nil)
		req.Header = tc.hdr
		if got := lifecycleapi.OwnPersonFullDevice(req); got != tc.want {
			t.Fatalf("%s: OwnPersonFullDevice=%v want %v", tc.name, got, tc.want)
		}
	}

	base := time.Date(2026, 12, 28, 5, 0, 0, 0, time.UTC)
	invRaw, _ := json.Marshal(map[string]any{
		"version": 1, "confirmed": 1,
		"items": []map[string]any{{
			"id":          "f1",
			"summary":     "Finding 1",
			"next":        "Action 1",
			"source":      "audit#1",
			"reported_at": base.Add(time.Second),
			"disposition": map[string]any{"id": "f1", "follow_up_todo_id": "t1"},
		}},
	})

	rapid.Check(t, func(rt *rapid.T) {
		initRev := rapid.Int64Range(0, 5).Draw(rt, "init_rev")
		st := &memIntentStore{
			cur:     db.TodoRow{ID: "t1", StateRevision: initRev, CreatedAt: base, UpdatedAt: base.Add(2 * time.Second)},
			sources: []db.TodoSupervisionRow{{TodoID: "p1", InvestigationFindings: invRaw}},
		}
		var seq atomic.Int64
		clock := base.Add(10 * time.Second)
		h := lifecycleapi.ServeTodoDecisionCreate(
			func(r *http.Request) bool {
				role, present, valid := assistantwire.SingleRoleHeader(r)
				return valid && (!present || role == "" || role == "full" || role == "extension")
			},
			func(context.Context, http.ResponseWriter) (any, bool) { return st, true },
			func(id string) bool { return id == "t1" },
			func(w http.ResponseWriter, _ *http.Request, _, _ string) { w.WriteHeader(http.StatusOK) },
			func() string { return fmt.Sprintf("dec_%d", seq.Add(1)) },
			func() time.Time {
				clock = clock.Add(time.Second)
				return clock
			},
			func(s string) string { return strings.TrimSpace(s) },
			func(context.Context, any, db.TodoDecisionRow) (bool, error) { return true, nil },
			nil,
			func(w http.ResponseWriter, err error) { http.Error(w, err.Error(), http.StatusInternalServerError) },
		)

		roleKeys := []string{assistantwire.RoleHeader, "x-persona-role", "X-PERSONA-ROLE"}
		personKeys := []string{assistantwire.PersonHeader, "x-persona-person", "X-PERSONA-PERSON"}
		extKeys := []string{assistantwire.ExtensionHeader, "x-persona-extension", "X-PERSONA-EXTENSION"}

		steps := rapid.IntRange(5, 16).Draw(rt, "steps")
		for step := range steps {
			hdr := make(http.Header)
			for range rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("role_n_%d", step)) {
				k := rapid.SampledFrom(roleKeys).Draw(rt, fmt.Sprintf("rk_%d", step))
				v := rapid.SampledFrom([]string{"full", "readonly", "answer", "extension", "", " full "}).Draw(rt, fmt.Sprintf("rv_%d", step))
				hdr[k] = append(hdr[k], v)
			}
			for range rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("person_n_%d", step)) {
				k := rapid.SampledFrom(personKeys).Draw(rt, fmt.Sprintf("pk_%d", step))
				v := rapid.SampledFrom([]string{"1", "0", "", " 1 ", "true"}).Draw(rt, fmt.Sprintf("pv_%d", step))
				hdr[k] = append(hdr[k], v)
			}
			for range rapid.IntRange(0, 1).Draw(rt, fmt.Sprintf("ext_n_%d", step)) {
				k := rapid.SampledFrom(extKeys).Draw(rt, fmt.Sprintf("ek_%d", step))
				v := rapid.SampledFrom([]string{"", " ", "ext-1"}).Draw(rt, fmt.Sprintf("ev_%d", step))
				hdr[k] = append(hdr[k], v)
			}

			reqProbe := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/decisions", nil)
			reqProbe.Header = hdr
			wantOwn := refOwnPersonFullDevice(hdr)
			if gotOwn := lifecycleapi.OwnPersonFullDevice(reqProbe); gotOwn != wantOwn {
				rt.Fatalf("step %d: OwnPersonFullDevice(%v)=%v want %v", step, hdr, gotOwn, wantOwn)
			}

			// Exercise ServeTodoDecisionCreate with generated identity, version, reason, key, and supersedes_id.
			payload := map[string]any{"owner_cancel_intent": true}
			verMode := rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("ver_mode_%d", step))
			var sentVer *int64
			switch verMode {
			case 1:
				v := st.cur.StateRevision
				sentVer = &v
				payload["expected_version"] = v
			case 2:
				v := st.cur.StateRevision + 1
				sentVer = &v
				payload["expected_version"] = v
			case 3:
				v := int64(-1)
				sentVer = &v
				payload["expected_version"] = v
			}
			if reason := rapid.SampledFrom([]string{"", "Reason A", "Reason B"}).Draw(rt, fmt.Sprintf("reason_%d", step)); reason != "" {
				payload["reason"] = reason
			}
			if key := rapid.SampledFrom([]string{"", "key-1", "key-2"}).Draw(rt, fmt.Sprintf("key_%d", step)); key != "" {
				payload["idempotency_key"] = key
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("sup_%d", step)) && len(st.decisions) > 0 {
				payload["supersedes_id"] = st.decisions[len(st.decisions)-1].ID
			}

			raw, _ := json.Marshal(payload)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/t1/decisions", strings.NewReader(string(raw)))
			req.Header = hdr.Clone()
			req.SetPathValue("id", "t1")
			rec := httptest.NewRecorder()
			beforeCount := len(st.decisions)
			beforeRev := st.cur.StateRevision
			h(rec, req)

			// Auth invariant: non-own full devices NEVER succeed or mutate state.
			if !wantOwn {
				if rec.Code != http.StatusForbidden {
					rt.Fatalf("step %d: non-owner %v got status %d (%s), want 403", step, hdr, rec.Code, rec.Body.String())
				}
				if len(st.decisions) != beforeCount || st.cur.StateRevision != beforeRev {
					rt.Fatalf("step %d: rejected caller mutated state", step)
				}
				continue
			}

			// Version invariants for authorized full device.
			if sentVer != nil && *sentVer < 0 {
				if rec.Code != http.StatusBadRequest || len(st.decisions) != beforeCount {
					rt.Fatalf("step %d: negative expected_version got %d, want 400", step, rec.Code)
				}
				continue
			}
			if sentVer != nil && *sentVer != beforeRev {
				if rec.Code != http.StatusConflict || len(st.decisions) != beforeCount {
					rt.Fatalf("step %d: stale expected_version got %d, want 409", step, rec.Code)
				}
				continue
			}

			// StateRevision never advances on owner_cancel_intent issuance.
			if st.cur.StateRevision != beforeRev {
				rt.Fatalf("step %d: issuance changed state_revision from %d to %d", step, beforeRev, st.cur.StateRevision)
			}
			if rec.Code != http.StatusOK && rec.Code != http.StatusConflict {
				rt.Fatalf("step %d: unexpected status %d body=%s", step, rec.Code, rec.Body.String())
			}
		}
	})
}
