package taskapp

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// The hub's own automated deliveries are never owner answers, including the localized
// deploy-skip wake that carries no English header in older builds.
func TestAutomatedDeliverySourceIsNotOwnerText(t *testing.T) {
	envelope := inboxcontext.ForwardEnvelope("github", "gh:1", "reviewer", "CI failed", "Please re-check.",
		"todo_1", "https://example/repo/pull/1", "pull_request")
	wake := "[Persona wait_until — automated hub notification, not a user instruction]\nThe wait ended."
	prEvent := "[Persona PR Event — automated hub notification, not a user instruction]\nTask: T"
	deployWakes := []string{
		"Local deployment skipped the commit you were waiting for. Verify the reason.\n\nabc1234",
		"本机部署跳过了你在等的提交。先核对原因。\n\nabc1234",           // i18n-ignore: hub-rendered zh-Hans data
		"待機していたコミットがローカルデプロイでスキップされました。\n\nabc1234", // i18n-ignore: hub-rendered ja data
	}
	for _, text := range append([]string{envelope, wake, prEvent}, deployWakes...) {
		if prompts.UserAuthoredContext(text) {
			t.Fatal("raw automated text must not carry the owner sentinel")
		}
		if OwnerAuthoredDecisionText(text) {
			t.Fatalf("automated input was treated as owner text: %.80q", text)
		}
		// An attested send of the same template text is the owner quoting it: the hub route
		// proves the sender, so the source inference is exempted.
		if !OwnerAuthoredDecisionTextAttested(text) {
			t.Fatalf("attested owner quote of a system template was rejected: %.80q", text)
		}
	}
}

// The node-recovery wake is the manager's own system delivery after a long outage, not the owner's decision reply.
func TestNodeRecoveryWakeIsNotOwnerDecisionText(t *testing.T) {
	for _, isWaiter := range []bool{false, true} {
		text := FormatRecoveryWakeMessage("devbox", false, 32, "the task", isWaiter)
		if OwnerAuthoredDecisionText(text) {
			t.Fatalf("recovery wake treated as owner text: %.80q", text)
		}
	}
}

// Authentication exempts only the source inference for a system-shaped body. Content rules
// that are never an answer to a decision still reject an authenticated send.
func TestAttestedOwnerTextKeepsContentRules(t *testing.T) {
	envelope := inboxcontext.ForwardEnvelope("github", "gh:2", "reviewer", "Review", "Please look.",
		"todo_1", "https://example/repo/pull/2", "pull_request")
	if !OwnerAuthoredDecisionTextAttested(envelope) {
		t.Fatal("an owner-authenticated paste of a system envelope must count as owner text")
	}
	if OwnerAuthoredDecisionTextAttested("/compact") {
		t.Fatal("/compact must not answer a decision even when hub-authenticated")
	}
	if OwnerAuthoredDecisionTextAttested(prompts.RenderSideConversation("another conversation")) {
		t.Fatal("a side-conversation wrapper is another route, not the owner answering")
	}
	relay := prompts.RenderRelay(prompts.Relay{FromID: "conv-other", FromTitle: "Direction",
		Tool: "conversation_send", Hop: 1, MaxHops: 3, Text: "take this"})
	if OwnerAuthoredDecisionTextAttested(relay) {
		t.Fatal("an explicit relay envelope must not be exempted by authentication")
	}
	if !OwnerAuthoredDecisionTextAttested("我倾向先小范围灰度") {
		t.Fatal("ordinary owner free text must count")
	}
}

// The author=user sentinel protects a pasted system template even without hub attestation.
func TestProtectedPasteCountsAsOwner(t *testing.T) {
	envelope := inboxcontext.ForwardEnvelope("github", "gh:3", "reviewer", "Review", "Please look.",
		"todo_1", "https://example/repo/pull/3", "pull_request")
	protected := prompts.ProtectUserMessage(envelope)
	if !prompts.UserAuthoredContext(protected) || !OwnerAuthoredDecisionText(protected) {
		t.Fatal("a protected owner paste must still count as owner-authored")
	}
}

// OwnerSpokeContext maps the hub's sender classification onto the decision gate context.
func TestOwnerSpokeContext(t *testing.T) {
	if OwnerAttestedInput(OwnerSpokeContext(context.Background(), assistantwire.UserSpokeSenderPerson)) != true {
		t.Fatal("Sender=person must attest the owner")
	}
	if OwnerAttestedInput(OwnerSpokeContext(context.Background(), assistantwire.UserSpokeSenderOther)) {
		t.Fatal("Sender=other must not attest the owner")
	}
	if OwnerAttestedInput(OwnerSpokeContext(context.Background(), "")) {
		t.Fatal("an omitted sender (older hub) must not attest the owner")
	}
}
