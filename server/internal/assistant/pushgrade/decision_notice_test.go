package pushgrade

import (
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestDecisionPushReviewReceipt(t *testing.T) {
	zero, one := 0, 1
	for _, tc := range []struct {
		name   string
		result assistantwire.NotifyResult
		fail   bool
		want   string
	}{
		{"submitted", assistantwire.NotifyResult{OK: true, Devices: &one}, false, "Device delivery and display are not confirmed"},
		{"legacy", assistantwire.NotifyResult{OK: true}, false, "submitted your recommendation"},
		{"held", assistantwire.NotifyResult{Held: true, Reason: "attention", Devices: &zero}, false, `held back the decision push ("attention")`},
		{"muted", assistantwire.NotifyResult{Reason: ReasonMuted, Devices: &zero}, false, "muted"},
		{"cooldown", assistantwire.NotifyResult{Reason: ReasonNotifyCooldown}, false, "cooldown"},
		{"queued", assistantwire.NotifyResult{Queued: true}, false, "queued in the local outbox"},
		{"duplicate", assistantwire.NotifyResult{Unknown: true, Devices: &one}, false, "original outcome is unknown"},
		{"zero", assistantwire.NotifyResult{Devices: &zero}, false, "No device was available"},
		{"reason only", assistantwire.NotifyResult{Reason: MissedNoDevice}, false, "No device was available"},
		{"filtered", assistantwire.NotifyResult{Reason: MissedFiltered, Devices: &zero}, false, "filtered out all devices"},
		{"kept", assistantwire.NotifyResult{Devices: &zero, Kept: 1}, false, "kept for offline devices"},
		{"failure", assistantwire.NotifyResult{}, true, "request failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var err error
			receipt := &tc.result
			if tc.fail {
				err, receipt = errors.New("offline"), nil
			}
			notice := DecisionPushNotice(receipt, err)
			submitted := tc.name == "submitted" || tc.name == "legacy"
			if !strings.Contains(notice, tc.want) || strings.Contains(notice, "went to their phone") || strings.Contains(notice, `"OK" takes`) != submitted {
				t.Fatalf("notice = %q, want %q, submitted = %v", notice, tc.want, submitted)
			}
		})
	}
}
