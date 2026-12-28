package syncread

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/extensions/lark/internal/wire"
	"github.com/nwverse/persona/server/extensions/lark/syncread/syncreadtest"
)

func seedIndexedMessages(idx *memIndex, ids ...string) {
	for _, id := range ids {
		idx.recs[wire.KeyMessage+id] = wire.IndexRecord{Key: wire.KeyMessage + id}
	}
}

func TestModeIMOverlapThreadsDoNotStarvePendingWork(t *testing.T) {
	t.Run("resuming thread behind imChatThreadsMost overlap threads", func(t *testing.T) {
		clk := syncreadtest.NewClock()
		f := syncreadtest.NewOpen(t, clk)
		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", wire.TierFull)
		b.Mode = wire.ModeIM
		b.Budget = 5 * time.Minute

		f.Data("/open-apis/im/v1/chats", map[string]any{"items": []any{
			map[string]any{"chat_id": "oc_resume", "name": "Busy Topics", "chat_mode": "topic"},
		}})
		f.Data("/open-apis/search/v2/message", map[string]any{"items": []string{}})

		baseAt := syncreadtest.Now.Add(-10 * time.Minute)
		idx := newMemIndex()
		var pageItems []any
		for i := range imChatThreadsMost {
			id := fmt.Sprintf("om_ov_%d", i)
			th := fmt.Sprintf("omt_ov_%d", i)
			m := textMsg(id, "oc_resume", "ou_a", "overlap topic", baseAt.Add(time.Duration(i)*time.Second))
			m["thread_id"] = th
			pageItems = append(pageItems, m)
			seedIndexedMessages(idx, id)
		}
		// Resuming thread whose root was already committed on the previous run.
		resumeAt := baseAt.Add(time.Duration(imChatThreadsMost) * time.Second)
		resumeRoot := textMsg("om_resume_root", "oc_resume", "ou_a", "resuming root", resumeAt)
		resumeRoot["thread_id"] = "omt_resume"
		pageItems = append(pageItems, resumeRoot)
		seedIndexedMessages(idx, "om_resume_root")

		lateReply := textMsg("om_resume_tail", "oc_resume", "ou_b", "tail reply", resumeAt.Add(2*time.Minute))
		lateReply["thread_id"] = "omt_resume"

		f.Handle("/open-apis/im/v1/messages", func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Query().Get("container_id") {
			case "oc_resume":
				syncreadtest.WriteData(w, map[string]any{"items": pageItems})
			case "omt_resume":
				syncreadtest.WriteData(w, map[string]any{"items": []any{lateReply}})
			default:
				syncreadtest.WriteData(w, map[string]any{"items": []any{}})
			}
		})

		cursors := map[string]string{
			"im:oc_resume":                  syncreadtest.MsgTime(resumeAt),
			threadCursorStem + "omt_resume": syncreadtest.MsgTime(resumeAt.Add(time.Minute)),
		}
		res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
		if err != nil {
			t.Fatal(err)
		}
		if got := res.Cursors[threadCursorStem+"omt_resume"]; got != "done" {
			t.Fatalf("resuming thread cursor = %q, want done (starved by overlap threads)", got)
		}
		found := false
		for _, m := range res.Messages {
			if m.ID == "om_resume_tail" {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing om_resume_tail from resumed thread; got %d messages", len(res.Messages))
		}
	})

	t.Run("page 2 behind overlap burst on page 1", func(t *testing.T) {
		clk := syncreadtest.NewClock()
		f := syncreadtest.NewOpen(t, clk)
		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", wire.TierFull)
		b.Mode = wire.ModeIM
		b.Budget = 5 * time.Minute

		f.Data("/open-apis/im/v1/chats", map[string]any{"items": []any{
			map[string]any{"chat_id": "oc_p2", "name": "Multi Page Topics", "chat_mode": "topic"},
		}})
		f.Data("/open-apis/search/v2/message", map[string]any{"items": []string{}})

		baseAt := syncreadtest.Now.Add(-10 * time.Minute)
		idx := newMemIndex()
		var page1 []any
		overlapN := imChatThreadsMost + 2
		for i := range overlapN {
			id := fmt.Sprintf("om_p1_%d", i)
			th := fmt.Sprintf("omt_p1_%d", i)
			m := textMsg(id, "oc_p2", "ou_a", "overlap topic", baseAt.Add(time.Duration(i)*time.Second))
			m["thread_id"] = th
			page1 = append(page1, m)
			seedIndexedMessages(idx, id)
		}
		oldAt := baseAt.Add(time.Duration(overlapN) * time.Second)
		p2At := oldAt.Add(30 * time.Second)
		p2Msg := textMsg("om_p2_new", "oc_p2", "ou_b", "new message on page 2", p2At)

		f.Handle("/open-apis/im/v1/messages", func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			if q.Get("container_id") == "oc_p2" {
				if q.Get("page_token") == "" {
					syncreadtest.WriteData(w, map[string]any{"items": page1, "has_more": true, "page_token": "p2"})
					return
				}
				syncreadtest.WriteData(w, map[string]any{"items": []any{p2Msg}})
				return
			}
			syncreadtest.WriteData(w, map[string]any{"items": []any{}})
		})

		cursors := map[string]string{"im:oc_p2": syncreadtest.MsgTime(oldAt)}
		res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, m := range res.Messages {
			if m.ID == "om_p2_new" {
				found = true
			}
		}
		if !found {
			t.Fatalf("page 2 message om_p2_new starved by page 1 overlap threads")
		}
		if got := res.Cursors["im:oc_p2"]; got != syncreadtest.MsgTime(p2At) {
			t.Fatalf("chat cursor = %q, want %q", got, syncreadtest.MsgTime(p2At))
		}
	})

	t.Run("new plain message behind overlap burst on same page", func(t *testing.T) {
		clk := syncreadtest.NewClock()
		f := syncreadtest.NewOpen(t, clk)
		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", wire.TierFull)
		b.Mode = wire.ModeIM
		b.Budget = 5 * time.Minute

		f.Data("/open-apis/im/v1/chats", map[string]any{"items": []any{
			map[string]any{"chat_id": "oc_plain", "name": "Burst Plus Plain", "chat_mode": "topic"},
		}})
		f.Data("/open-apis/search/v2/message", map[string]any{"items": []string{}})

		baseAt := syncreadtest.Now.Add(-10 * time.Minute)
		idx := newMemIndex()
		var pageItems []any
		overlapN := imChatThreadsMost + 2
		for i := range overlapN {
			id := fmt.Sprintf("om_ovp_%d", i)
			th := fmt.Sprintf("omt_ovp_%d", i)
			m := textMsg(id, "oc_plain", "ou_a", "overlap topic", baseAt.Add(time.Duration(i)*time.Second))
			m["thread_id"] = th
			pageItems = append(pageItems, m)
			seedIndexedMessages(idx, id)
		}
		oldAt := baseAt.Add(time.Duration(overlapN) * time.Second)
		newAt := oldAt.Add(30 * time.Second)
		plainNew := textMsg("om_plain_new", "oc_plain", "ou_b", "new plain message", newAt)
		pageItems = append(pageItems, plainNew)

		f.Handle("/open-apis/im/v1/messages", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("container_id") == "oc_plain" {
				syncreadtest.WriteData(w, map[string]any{"items": pageItems})
				return
			}
			syncreadtest.WriteData(w, map[string]any{"items": []any{}})
		})

		cursors := map[string]string{"im:oc_plain": syncreadtest.MsgTime(oldAt)}
		res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, m := range res.Messages {
			if m.ID == "om_plain_new" {
				found = true
			}
		}
		if !found {
			t.Fatalf("new plain message om_plain_new starved by overlap threads")
		}
		if got := res.Cursors["im:oc_plain"]; got != syncreadtest.MsgTime(newAt) {
			t.Fatalf("chat cursor = %q, want %q", got, syncreadtest.MsgTime(newAt))
		}
	})
}

func TestKnownOverlapLateRepliesCapturedWhenQuotaRemains(t *testing.T) {
	t.Run("ModeIM same page unseen thread with remaining quota", func(t *testing.T) {
		clk := syncreadtest.NewClock()
		f := syncreadtest.NewOpen(t, clk)
		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", wire.TierFull)
		b.Mode = wire.ModeIM
		b.Budget = 5 * time.Minute

		f.Data("/open-apis/im/v1/chats", map[string]any{"items": []any{
			map[string]any{"chat_id": "oc_quota", "name": "Quota Room", "chat_mode": "topic"},
		}})
		f.Data("/open-apis/search/v2/message", map[string]any{"items": []string{}})

		baseAt := syncreadtest.Now.Add(-10 * time.Minute)
		idx := newMemIndex()
		ov1 := textMsg("om_ov_1", "oc_quota", "ou_a", "overlap root 1", baseAt)
		ov1["thread_id"] = "omt_ov_1"
		ov2 := textMsg("om_ov_2", "oc_quota", "ou_a", "overlap root 2", baseAt.Add(10*time.Second))
		ov2["thread_id"] = "omt_ov_2"
		seedIndexedMessages(idx, "om_ov_1", "om_ov_2")

		oldAt := baseAt.Add(20 * time.Second)
		newRootAt := oldAt.Add(30 * time.Second)
		newRoot := textMsg("om_new_root", "oc_quota", "ou_b", "new root", newRootAt)
		newRoot["thread_id"] = "omt_new"

		lateReply := textMsg("om_late_reply", "oc_quota", "ou_c", "late reply inside overlap", newRootAt.Add(5*time.Second))
		lateReply["thread_id"] = "omt_ov_1"
		newReply := textMsg("om_new_reply", "oc_quota", "ou_b", "new reply", newRootAt.Add(10*time.Second))
		newReply["thread_id"] = "omt_new"

		f.Handle("/open-apis/im/v1/messages", func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Query().Get("container_id") {
			case "oc_quota":
				syncreadtest.WriteData(w, map[string]any{"items": []any{ov1, ov2, newRoot}})
			case "omt_ov_1":
				syncreadtest.WriteData(w, map[string]any{"items": []any{lateReply}})
			case "omt_new":
				syncreadtest.WriteData(w, map[string]any{"items": []any{newReply}})
			default:
				syncreadtest.WriteData(w, map[string]any{"items": []any{}})
			}
		})

		cursors := map[string]string{"im:oc_quota": syncreadtest.MsgTime(oldAt)}
		res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]bool{}
		for _, m := range res.Messages {
			got[string(m.ID)] = true
		}
		if !got["om_late_reply"] {
			t.Fatalf("missed late reply om_late_reply in known overlap thread despite remaining quota (got %v)", got)
		}
		if !got["om_new_reply"] {
			t.Fatalf("missed new thread reply om_new_reply (got %v)", got)
		}
	})

	t.Run("ModeIM next page pending with remaining quota", func(t *testing.T) {
		clk := syncreadtest.NewClock()
		f := syncreadtest.NewOpen(t, clk)
		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", wire.TierFull)
		b.Mode = wire.ModeIM
		b.Budget = 5 * time.Minute

		f.Data("/open-apis/im/v1/chats", map[string]any{"items": []any{
			map[string]any{"chat_id": "oc_p2q", "name": "Multi Page Quota", "chat_mode": "topic"},
		}})
		f.Data("/open-apis/search/v2/message", map[string]any{"items": []string{}})

		baseAt := syncreadtest.Now.Add(-10 * time.Minute)
		idx := newMemIndex()
		ov1 := textMsg("om_ov_p1", "oc_p2q", "ou_a", "overlap root", baseAt)
		ov1["thread_id"] = "omt_ov_p1"
		seedIndexedMessages(idx, "om_ov_p1")

		oldAt := baseAt.Add(20 * time.Second)
		p2At := oldAt.Add(30 * time.Second)
		p2Msg := textMsg("om_p2_msg", "oc_p2q", "ou_b", "page 2 msg", p2At)
		lateReply := textMsg("om_p1_late", "oc_p2q", "ou_c", "late reply on p1 overlap thread", p2At.Add(5*time.Second))
		lateReply["thread_id"] = "omt_ov_p1"

		f.Handle("/open-apis/im/v1/messages", func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			switch q.Get("container_id") {
			case "oc_p2q":
				if q.Get("page_token") == "" {
					syncreadtest.WriteData(w, map[string]any{"items": []any{ov1}, "has_more": true, "page_token": "p2"})
					return
				}
				syncreadtest.WriteData(w, map[string]any{"items": []any{p2Msg}})
			case "omt_ov_p1":
				syncreadtest.WriteData(w, map[string]any{"items": []any{lateReply}})
			default:
				syncreadtest.WriteData(w, map[string]any{"items": []any{}})
			}
		})

		cursors := map[string]string{"im:oc_p2q": syncreadtest.MsgTime(oldAt)}
		res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]bool{}
		for _, m := range res.Messages {
			got[string(m.ID)] = true
		}
		if !got["om_p1_late"] {
			t.Fatalf("missed late reply om_p1_late on page 1 despite remaining quota (got %v)", got)
		}
		if !got["om_p2_msg"] {
			t.Fatalf("missed page 2 message om_p2_msg (got %v)", got)
		}
	})

	t.Run("ModeFull reads all overlap threads regardless of imChatThreadsMost", func(t *testing.T) {
		clk := syncreadtest.NewClock()
		f := syncreadtest.NewOpen(t, clk)
		s := newTestSyncer(t, clk)
		b := binding(f, "primary~a1", wire.TierFull)
		b.Mode = wire.ModeFull
		b.Budget = 5 * time.Minute

		f.Data("/open-apis/im/v1/chats", map[string]any{"items": []any{
			map[string]any{"chat_id": "oc_full", "name": "Full Mode Topics", "chat_mode": "topic"},
		}})
		f.Data("/open-apis/search/v2/message", map[string]any{"items": []string{}})
		f.Data("/open-apis/drive/v1/files", map[string]any{"files": []any{}})
		f.Data("/open-apis/wiki/v2/spaces", map[string]any{"items": []any{}})

		baseAt := syncreadtest.Now.Add(-10 * time.Minute)
		idx := newMemIndex()
		var pageItems []any
		overlapN := imChatThreadsMost + 2
		for i := range overlapN {
			id := fmt.Sprintf("om_f_ov_%d", i)
			th := fmt.Sprintf("omt_f_ov_%d", i)
			m := textMsg(id, "oc_full", "ou_a", "overlap topic", baseAt.Add(time.Duration(i)*time.Second))
			m["thread_id"] = th
			pageItems = append(pageItems, m)
			seedIndexedMessages(idx, id)
		}
		oldAt := baseAt.Add(time.Duration(overlapN) * time.Second)
		newAt := oldAt.Add(30 * time.Second)
		newRoot := textMsg("om_f_new", "oc_full", "ou_b", "new topic", newAt)
		newRoot["thread_id"] = "omt_f_new"
		pageItems = append(pageItems, newRoot)

		lastOverlapThread := fmt.Sprintf("omt_f_ov_%d", overlapN-1)
		lateReply := textMsg("om_f_late_reply", "oc_full", "ou_c", "late reply in ModeFull", newAt.Add(5*time.Second))
		lateReply["thread_id"] = lastOverlapThread

		f.Handle("/open-apis/im/v1/messages", func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Query().Get("container_id") {
			case "oc_full":
				syncreadtest.WriteData(w, map[string]any{"items": pageItems})
			case lastOverlapThread:
				syncreadtest.WriteData(w, map[string]any{"items": []any{lateReply}})
			default:
				syncreadtest.WriteData(w, map[string]any{"items": []any{}})
			}
		})

		cursors := map[string]string{"im:oc_full": syncreadtest.MsgTime(oldAt)}
		res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]bool{}
		for _, m := range res.Messages {
			got[string(m.ID)] = true
		}
		if !got["om_f_late_reply"] {
			t.Fatalf("ModeFull skipped known overlap thread %s and missed om_f_late_reply", lastOverlapThread)
		}
		if !got["om_f_new"] {
			t.Fatalf("ModeFull missed new thread root om_f_new")
		}
	})
}

func TestRapidModeIMOverlapAlwaysMakesProgress(t *testing.T) {
	clk := syncreadtest.NewClock()
	f := syncreadtest.NewOpen(t, clk)
	s := newTestSyncer(t, clk)

	f.Data("/open-apis/im/v1/chats", map[string]any{"items": []any{
		map[string]any{"chat_id": "oc_prop", "name": "Prop Chat", "chat_mode": "topic"},
	}})
	f.Data("/open-apis/search/v2/message", map[string]any{"items": []string{}})
	f.Data("/open-apis/drive/v1/files", map[string]any{"files": []any{}})
	f.Data("/open-apis/wiki/v2/spaces", map[string]any{"items": []any{}})

	rapid.Check(t, func(rt *rapid.T) {
		fullMode := rapid.Bool().Draw(rt, "fullMode")
		overlapCount := rapid.IntRange(0, imChatThreadsMost+10).Draw(rt, "overlapCount")
		pendingKind := rapid.IntRange(0, 3).Draw(rt, "pendingKind")

		b := binding(f, "primary~a1", wire.TierFull)
		if fullMode {
			b.Mode = wire.ModeFull
		} else {
			b.Mode = wire.ModeIM
		}
		b.Budget = 5 * time.Minute

		baseAt := syncreadtest.Now.Add(-10 * time.Minute)
		idx := newMemIndex()
		var page1 []any
		for i := range overlapCount {
			id := fmt.Sprintf("om_o_%d", i)
			th := fmt.Sprintf("omt_o_%d", i)
			m := textMsg(id, "oc_prop", "ou_a", "old topic", baseAt.Add(time.Duration(i)*time.Second))
			m["thread_id"] = th
			page1 = append(page1, m)
			seedIndexedMessages(idx, id)
		}
		oldAt := baseAt.Add(time.Duration(overlapCount) * time.Second)
		newAt := oldAt.Add(30 * time.Second)
		cursors := map[string]string{"im:oc_prop": syncreadtest.MsgTime(oldAt)}

		var wantID string
		var page2 []any
		priorityThreadsOnPage1 := 0
		switch pendingKind {
		case 0: // resuming thread with already-indexed root
			root := textMsg("om_res_root", "oc_prop", "ou_a", "res root", oldAt)
			root["thread_id"] = "omt_res"
			page1 = append(page1, root)
			seedIndexedMessages(idx, "om_res_root")
			cursors[threadCursorStem+"omt_res"] = syncreadtest.MsgTime(oldAt.Add(5 * time.Second))
			wantID = "om_res_reply"
			priorityThreadsOnPage1 = 1
		case 1: // new message on page 2
			page2 = []any{textMsg("om_p2_target", "oc_prop", "ou_b", "p2 target", newAt)}
			wantID = "om_p2_target"
		case 2: // new plain message at end of page 1
			page1 = append(page1, textMsg("om_plain_target", "oc_prop", "ou_b", "plain target", newAt))
			wantID = "om_plain_target"
		case 3: // unseen new thread on page 1
			root := textMsg("om_unseen_root", "oc_prop", "ou_b", "unseen root", newAt)
			root["thread_id"] = "omt_unseen"
			page1 = append(page1, root)
			wantID = "om_unseen_reply"
			priorityThreadsOnPage1 = 1
		}

		// Attach a late reply to the last overlap thread (if any exist).
		lastOverlapTh := ""
		if overlapCount > 0 {
			lastOverlapTh = fmt.Sprintf("omt_o_%d", overlapCount-1)
		}

		f.Handle("/open-apis/im/v1/messages", func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			switch q.Get("container_id") {
			case "oc_prop":
				if q.Get("page_token") == "" {
					resp := map[string]any{"items": page1}
					if len(page2) > 0 {
						resp["has_more"] = true
						resp["page_token"] = "p2"
					}
					syncreadtest.WriteData(w, resp)
					return
				}
				syncreadtest.WriteData(w, map[string]any{"items": page2})
			case "omt_res":
				rep := textMsg("om_res_reply", "oc_prop", "ou_b", "res reply", newAt)
				rep["thread_id"] = "omt_res"
				syncreadtest.WriteData(w, map[string]any{"items": []any{rep}})
			case "omt_unseen":
				rep := textMsg("om_unseen_reply", "oc_prop", "ou_b", "unseen reply", newAt.Add(time.Second))
				rep["thread_id"] = "omt_unseen"
				syncreadtest.WriteData(w, map[string]any{"items": []any{rep}})
			case lastOverlapTh:
				if lastOverlapTh != "" {
					rep := textMsg("om_ov_late_reply", "oc_prop", "ou_c", "overlap late reply", newAt.Add(2*time.Second))
					rep["thread_id"] = lastOverlapTh
					syncreadtest.WriteData(w, map[string]any{"items": []any{rep}})
					return
				}
				syncreadtest.WriteData(w, map[string]any{"items": []any{}})
			default:
				syncreadtest.WriteData(w, map[string]any{"items": []any{}})
			}
		})

		res, err := s.Run(t.Context(), b, staticToken("tok"), cursors, idx)
		if err != nil {
			rt.Fatalf("Run error: %v", err)
		}
		got := map[string]bool{}
		for _, m := range res.Messages {
			got[string(m.ID)] = true
		}
		if !got[wantID] {
			rt.Fatalf("pending work %s (full=%t, kind=%d, overlap=%d) starved", wantID, fullMode, pendingKind, overlapCount)
		}
		// Whenever ModeFull is used, or ModeIM still has budget for every overlap
		// thread alongside priority threads and any next-page reserve, the late
		// reply on the last overlap thread must not be skipped.
		reserve := 0
		if len(page2) > 0 {
			reserve = 1
		}
		withinBudget := fullMode || (overlapCount+priorityThreadsOnPage1+reserve <= imChatThreadsMost)
		if overlapCount > 0 && withinBudget && !got["om_ov_late_reply"] {
			rt.Fatalf("missed om_ov_late_reply despite available quota (full=%t, kind=%d, overlap=%d)", fullMode, pendingKind, overlapCount)
		}
	})
}
