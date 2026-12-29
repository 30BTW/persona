package assistant

import (
	"context"
	"testing"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestWaitPreparedCardPreservesOutwardPreviewReviewFloor(t *testing.T) {
	cases := []struct {
		name        string
		tool        string
		outward     bool
		preview     *proto.ApprovalMessagePreview
		priorReview bool
		wantReview  bool
	}{
		{
			name:       "missing preview outward card",
			tool:       "larkx_send",
			outward:    true,
			wantReview: true,
		},
		{
			name:       "blank preview body outward card",
			tool:       "larkx_send",
			outward:    true,
			preview:    &proto.ApprovalMessagePreview{Channel: "larkx_send", Operation: "send", Body: "  "},
			wantReview: true,
		},
		{
			name:       "truncated preview outward card",
			tool:       "mail_send",
			outward:    true,
			preview:    &proto.ApprovalMessagePreview{Channel: "mail_send", Operation: "send", Body: "hi", Truncated: true, TruncationReason: proto.MessagePreviewTruncationPreview},
			wantReview: true,
		},
		{
			name:        "full preview preserves constructor review floor",
			tool:        "larkx_send",
			outward:     true,
			preview:     &proto.ApprovalMessagePreview{Channel: "larkx_send", Operation: "send", Body: "hello"},
			priorReview: true,
			wantReview:  true,
		},
		{
			name:        "non outward card keeps ownCard reset",
			tool:        "persona_settings",
			priorReview: true,
			wantReview:  false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ft := newFleetTest(t)
			id := "ix_preview_floor_" + tc.tool
			ix := proto.Interaction{
				ID: id, MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission,
				ToolName: tc.tool, Summary: "Send outward preview", OutwardWrite: tc.outward,
				MessagePreview: tc.preview, RequiresReview: tc.priorReview,
				ExpiresAt: time.Now().Add(time.Hour),
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _ = ft.s.waitPreparedCard(context.Background(), ix, approvalops.Operation{
					Apply: func(context.Context, proto.Resolution) (string, error) { return "applied", nil },
				})
			}()
			got := ft.waitPending(1)[0]
			if got.ID != id || got.RequiresReview != tc.wantReview {
				t.Fatalf("pending card = id %q RequiresReview=%v, want %v", got.ID, got.RequiresReview, tc.wantReview)
			}
			ft.st.fmu.Lock()
			var stored *proto.Interaction
			for i := range ft.st.recs {
				if ft.st.recs[i].Interaction.ID == id {
					cp := ft.st.recs[i].Interaction
					stored = &cp
				}
			}
			ft.st.fmu.Unlock()
			if stored == nil || stored.RequiresReview != tc.wantReview {
				t.Fatalf("persisted card = %+v, want RequiresReview=%v", stored, tc.wantReview)
			}
			waitFor(t, "dispatched card "+id, func() bool {
				for _, p := range ft.f.pushed() {
					if p.Interaction != nil && p.Interaction.ID == id {
						return p.Interaction.RequiresReview == tc.wantReview
					}
				}
				return false
			})
			no := false
			if err := ft.s.resolve(id, proto.Resolution{Allow: &no}); err != nil {
				t.Fatalf("resolve deny: %v", err)
			}
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("waitPreparedCard did not return after deny")
			}
			ft.waitPending(0)
		})
	}
}
