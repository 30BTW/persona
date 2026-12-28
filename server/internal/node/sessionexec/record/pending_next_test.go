package record

import (
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestPendingForNext(t *testing.T) {
	recorded := func(id string) bool { return id == "recorded" }
	web := &proto.ContentTaint{SourceClass: proto.TaintSourceWeb}
	var taints PendingTaintBook
	taints.Record("marked", web, false)
	taints.Record("recorded", web, false)
	taints.Record("ended", web, false)
	taints.Record("ended", nil, true)
	next := taints.ForNext(recorded)
	if !next.Get("marked").Active() || next.Get("recorded") != nil || next.Get("ended") != nil {
		t.Fatalf("carried %+v", next)
	}
	cur, cleared := web.Clone(), false
	if !next.Reconcile("ended", &cur, &cleared) || cur != nil || !cleared {
		t.Fatalf("the clear was not carried: %+v, %v", cur, cleared)
	}
	next.Delete("marked")
	if !taints.Get("marked").Active() {
		t.Fatal("both connections hold one book")
	}

	var limits PendingBoundaryBook
	limits.Record("marked", &proto.BoundaryConstraints{NoOutwardSend: true})
	limits.Record("recorded", &proto.BoundaryConstraints{NoOutwardSend: true})
	carried := limits.ForNext(recorded)
	carried.Record("marked", &proto.BoundaryConstraints{NoFileWrites: true})
	if !carried.Get("marked").Equal(&proto.BoundaryConstraints{NoOutwardSend: true, NoFileWrites: true}) || carried.Get("recorded") != nil {
		t.Fatalf("carried %+v", carried)
	}
	if !limits.Get("marked").Equal(&proto.BoundaryConstraints{NoOutwardSend: true}) {
		t.Fatal("both connections hold one book")
	}
}

// Whenever connections change, each session is held to what it would be on one connection: nothing pending is lost or
// loosened, and nothing ended comes back.
func TestPendingAcrossConnections(t *testing.T) {
	type row struct {
		taint   *proto.ContentTaint
		cleared bool
		limits  *proto.BoundaryConstraints
	}
	type store struct {
		rows   map[string]row
		taints PendingTaintBook
		limits PendingBoundaryBook
	}
	held := func(s *store, id string) (bool, *proto.BoundaryConstraints) {
		if v, ok := s.rows[id]; ok {
			return v.taint.Active(), v.limits
		}
		return s.taints.Get(id).Active(), s.limits.Get(id)
	}
	ids := []string{"a", "b", "c"}
	bounds := []*proto.BoundaryConstraints{{NoOutwardSend: true}, {NoGitPushMerge: true}, {WritableRoots: []string{"/w"}}, {WritableRoots: []string{"/w/a"}}}
	rapid.Check(t, func(t *rapid.T) {
		one, now := &store{rows: map[string]row{}}, &store{rows: map[string]row{}} // one connection throughout, and the current of many
		for range rapid.IntRange(1, 30).Draw(t, "steps") {
			id, op := rapid.SampledFrom(ids).Draw(t, "id"), rapid.SampledFrom([]string{"mark", "clear", "limit", "record", "cleared record", "reconnect"}).Draw(t, "op")
			bound := rapid.SampledFrom(bounds).Draw(t, "limits")
			for _, s := range []*store{one, now} {
				v, recorded := s.rows[id]
				switch web := (&proto.ContentTaint{SourceClass: proto.TaintSourceWeb}); {
				case op == "mark" && recorded:
					v.taint, v.cleared = web, false
				case op == "mark":
					s.taints.Record(id, web, false)
				case op == "clear" && recorded:
					v.taint, v.cleared = nil, true
				case op == "clear":
					s.taints.Record(id, nil, true)
				case op == "limit" && recorded:
					v.limits = proto.MergeBoundaryConstraints(v.limits, bound)
				case op == "limit":
					s.limits.Record(id, bound)
				case op == "record" && !recorded:
					s.taints.Reconcile(id, &v.taint, &v.cleared)
					s.limits.Reconcile(id, &v.limits)
				case op == "cleared record" && !recorded: // moved here from another id: its clear leaves what is pending behind
					v.cleared = true
					s.limits.Reconcile(id, &v.limits)
				}
				if recorded || op == "record" || op == "cleared record" {
					s.rows[id] = v
				}
			}
			if op == "reconnect" {
				known := func(id string) bool { _, ok := now.rows[id]; return ok }
				next := &store{rows: map[string]row{}, taints: now.taints.ForNext(known), limits: now.limits.ForNext(known)}
				for id, v := range now.rows { // what the hub was sent, without the clear itself
					v.cleared = false
					next.taints.Reconcile(id, &v.taint, &v.cleared)
					next.limits.Reconcile(id, &v.limits)
					next.rows[id] = v
				}
				now = next
			}
			for _, id := range ids {
				wantTaint, want := held(one, id)
				if tainted, limits := held(now, id); tainted != wantTaint || !limits.Equal(want) {
					t.Fatalf("after %s, %s is tainted %v and held to %+v; want %v and %+v", op, id, tainted, limits, wantTaint, want)
				}
			}
		}
	})
}
