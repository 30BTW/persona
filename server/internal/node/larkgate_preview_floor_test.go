package node

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestLarkOutboundPreviewReviewFloor(t *testing.T) {
	cases := map[string]struct {
		ix   proto.Interaction
		want bool
	}{
		"no preview": {
			ix:   proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true},
			want: true,
		},
		"no preview with editable": {
			ix:   proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true, EditableText: "draft"},
			want: true,
		},
		"empty body": {
			ix:   proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true, MessagePreview: &proto.ApprovalMessagePreview{Body: "  "}},
			want: true,
		},
		"truncated": {
			ix:   proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true, MessagePreview: &proto.ApprovalMessagePreview{Body: "hi", Truncated: true}},
			want: true,
		},
		"full preview": {
			ix:   proto.Interaction{Kind: proto.IxPermission, OutwardWrite: true, MessagePreview: &proto.ApprovalMessagePreview{Body: "hi"}},
			want: false,
		},
		"not outward": {
			ix:   proto.Interaction{Kind: proto.IxPermission},
			want: false,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ix := tc.ix
			enforceLarkOutboundPreviewReviewFloor(&ix)
			if ix.RequiresReview != tc.want {
				t.Fatalf("RequiresReview = %v, want %v", ix.RequiresReview, tc.want)
			}
		})
	}
}
