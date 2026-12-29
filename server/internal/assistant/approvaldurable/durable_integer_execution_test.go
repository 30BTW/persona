package approvaldurable

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDurableAssistantSettingIntegerValueDecodesAfterRestart(t *testing.T) {
	d := BuildAssistantSetting(
		assistantwire.ToolCall{MachineID: "m1", SessionID: "s1"}, "persona_settings", "set", "example.count",
		json.RawMessage(`{"count":15,"limit":900}`), i18n.Lang("en"),
		"proposal", "digest", false, false,
		proto.Interaction{ID: "ix_integer"}, "", "", "",
	)
	if d == nil {
		t.Fatal("no durable descriptor")
	}
	var restored approvalops.Durable
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	var args assistantSettingDurableArgs
	if err := json.Unmarshal(restored.CanonicalArgs(), &args); err != nil {
		t.Fatalf("decode setting args %s: %v", restored.CanonicalArgs(), err)
	}
	var value struct {
		Count int `json:"count"`
		Limit int `json:"limit"`
	}
	if err := json.Unmarshal(args.Value, &value); err != nil {
		t.Fatalf("decode setting value %s: %v", args.Value, err)
	}
	if value.Count != 15 || value.Limit != 900 {
		t.Fatalf("setting value = %+v", value)
	}
	var meta assistantSettingDurableMeta
	if err := json.Unmarshal(restored.Meta(), &meta); err != nil || meta.Proposal != "proposal" {
		t.Fatalf("setting meta %s = %+v, err %v", restored.Meta(), meta, err)
	}
}

func TestDurableAssistantBatchSettingIntegerValuesDecodeAfterRestart(t *testing.T) {
	d := BuildAssistantSetting(
		assistantwire.ToolCall{MachineID: "m1", SessionID: "s1"}, "persona_settings",
		settings.BatchAction, "", json.RawMessage(`{"changes":[{"action":"set","setting":"example.count","value":15}]}`), i18n.Lang("en"),
		"proposal", "digest", false, false,
		proto.Interaction{ID: "ix_batch_integer"}, "", "", "",
	)
	if d == nil {
		t.Fatal("no durable descriptor")
	}
	var restored approvalops.Durable
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	var envelope assistantSettingDurableArgs
	if err := json.Unmarshal(restored.CanonicalArgs(), &envelope); err != nil {
		t.Fatal(err)
	}
	req, err := settings.ParseBatchDurable(envelope.Value)
	if err != nil {
		t.Fatalf("ParseBatchDurable(%s): %v", envelope.Value, err)
	}
	changes := req.Changes()
	if len(changes) != 1 || string(changes[0].Value()) != "15" {
		t.Fatalf("batch changes = %+v, want one value 15", changes)
	}
	var count int
	if err := json.Unmarshal(changes[0].Value(), &count); err != nil || count != 15 {
		t.Fatalf("batch integer value %s: count %d err %v", changes[0].Value(), count, err)
	}
}

func TestDurableMessageSendIntegerMetaDecodesAfterRestart(t *testing.T) {
	d, err := approvalops.NewDurable(approvalops.FamilyMessageSend, "message_send",
		json.RawMessage(`{"channel":"mail","target":"me@example.com","text":"hello","idempotency_key":"k"}`))
	if err != nil {
		t.Fatal(err)
	}
	meta := MessageSendDurableMeta{
		SendID:                "send_1",
		UnresolvedEntityCount: 10,
		PayloadHashVersion:    1,
		LintReport:            &proto.VoiceLintReport{Observations: []proto.VoiceLintObservation{{Count: 15}}},
		ToneCard:              proto.ToneCardRef{ID: "tone", Version: 10},
	}
	d, err = d.WithMeta(meta)
	if err != nil {
		t.Fatal(err)
	}
	var restored approvalops.Durable
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	var in MessageSendInput
	if err := json.Unmarshal(restored.CanonicalArgs(), &in); err != nil {
		t.Fatalf("decode message args %s: %v", restored.CanonicalArgs(), err)
	}
	if in.Channel != "mail" || in.Target != "me@example.com" {
		t.Fatalf("message args = %+v", in)
	}
	var gotMeta MessageSendDurableMeta
	if err := json.Unmarshal(restored.Meta(), &gotMeta); err != nil {
		t.Fatalf("decode message meta %s: %v", restored.Meta(), err)
	}
	if gotMeta.UnresolvedEntityCount != 10 || gotMeta.PayloadHashVersion != 1 {
		t.Fatalf("message integer meta = unresolved %d, hash version %d",
			gotMeta.UnresolvedEntityCount, gotMeta.PayloadHashVersion)
	}
	if len(gotMeta.LintReport.Observations) != 1 || gotMeta.LintReport.Observations[0].Count != 15 ||
		gotMeta.ToneCard.Version != 10 {
		t.Fatalf("nested message integer meta = lint %+v tone %+v", gotMeta.LintReport, gotMeta.ToneCard)
	}
}

// A changed descriptor must be rejected before reading any live sender data.
type blockedMessagePort struct{ MessageSendPort }

func (blockedMessagePort) OutboundSendBlocked(context.Context, string, string) bool { return true }

func TestDurableMessageSendChangedDraftRejectedBeforeDispatch(t *testing.T) {
	yes := true
	for _, text := range []string{
		`Hi <at user_id="ou_two">Alice</at>`,
		`Hi <at user_id="ou_one">Bob</at>`,
		`Bye <at user_id="ou_one">Alice</at>`,
	} {
		args, err := json.Marshal(MessageSendInput{Channel: "example", Target: "group", Text: text})
		if err != nil {
			t.Fatal(err)
		}
		d, err := approvalops.NewDurable(approvalops.FamilyMessageSend, "message_send", args)
		if err != nil {
			t.Fatal(err)
		}
		d, err = d.WithMeta(MessageSendDurableMeta{SendID: "test", PayloadHashVersion: 2, FrozenEditableText: "Hi @Alice", FrozenDraftMentions: []connectorwire.OutboundMention{{Ref: "ou_one", Name: "Alice"}}})
		if err != nil {
			t.Fatal(err)
		}
		_, err = (MessageSendFlow{}).ExecuteDurable(blockedMessagePort{}, t.Context(), d, proto.Resolution{Allow: &yes})
		if !errors.Is(err, outboundvoice.ErrApprovedTextMismatch) {
			t.Fatalf("changed draft reached dispatch: %v", err)
		}
	}
}
