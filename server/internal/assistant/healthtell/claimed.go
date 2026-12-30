package healthtell

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ClaimedDelivery is the Manager's trusted answer to the plugin's TellDelivery port. The plugin owns the sentence, its
// attempts and its order; the Manager chooses the conversation and keeps one send receipt per key.
type ClaimedDelivery struct {
	accepted   bool
	unknown    bool
	deliveryID string
	machineID  string
	sessionID  string
	sentAt     time.Time // of a kept receipt
}

// sendReceipts is the Manager's own send ledger (sent_messages, db/sent.go), the one inbox replies use: a claim fixes
// the destination before anything goes out, and a claim that may have gone out is never taken again.
type sendReceipts interface {
	ClaimSend(ctx context.Context, id, machine, session string) (string, error)
	SettleSend(ctx context.Context, id, state string) error
	ReadSendReceipt(ctx context.Context, id string) (db.SendReceipt, bool, error)
}

var _ sendReceipts = (*db.DB)(nil)

var (
	// ErrHealthDisabled tells the plugin worker that Health is switched off. The row stays received and is resumed in
	// order when Health is enabled again; it must not consume an attempt or become failed.
	ErrHealthDisabled = errors.New("health delivery is disabled")
	// ErrDeliveryWaits is the same answer for another reason: nothing was sent, and the sentence waits without using
	// an attempt. Its computer is offline, or the plugin is too old to say when the sentence was received, so it may
	// be one an earlier release left behind.
	ErrDeliveryWaits = errors.New("health delivery waits")

	errStoreUnavailable = errors.New("health send receipts unavailable")
)

// receiptID is key's receipt. The prefix keeps it apart from the message id the hub records the same send under, since
// a hub and its manager may share one database.
func receiptID(key string) string { return "health:" + key }

// DeliverClaimed sends one sentence into Health at most once per key: into the ongoing or the day's training chat, or
// as a new conversation. Only a proof that nothing went out frees the key for another try.
func (c *Component) DeliverClaimed(ctx context.Context, id, text, key string, receivedAt time.Time) (ClaimedDelivery, error) {
	if c.isHealthDisabled() {
		return ClaimedDelivery{}, ErrHealthDisabled
	}
	if receivedAt.IsZero() {
		return ClaimedDelivery{}, ErrDeliveryWaits
	}
	receipts, ok := c.host.Store().(sendReceipts)
	if !ok {
		return ClaimedDelivery{}, errStoreUnavailable
	}
	if out, found, err := c.sentBefore(ctx, receipts, key); err != nil || found {
		return out, err
	}
	release, ongoing := c.lockMainChat(ctx)
	defer release()
	day := receivedAt.In(c.host.Location(ctx)).Format("2006-01-02")
	var chat assistantwire.SessionRef
	if ongoing {
		var err error
		if chat, err = c.readMainChat(ctx); err != nil {
			return ClaimedDelivery{}, err
		}
	} else {
		chat, _ = c.TrainingChat(ctx, day)
	}
	// The ongoing chat may have moved to another computer, which its own send resolves.
	if chat.SessionID != "" && (ongoing || c.computerOnline(ctx)) {
		out, gone, err := c.continueChat(ctx, receipts, chat, ongoing, id, text, key)
		if !gone {
			return out, err
		}
	}
	if !c.computerOnline(ctx) {
		return ClaimedDelivery{}, ErrDeliveryWaits
	}
	return c.startChat(ctx, receipts, text, key, func(ctx context.Context, ref assistantwire.SessionRef) {
		if ongoing {
			c.keepMainChat(ctx, ref, chat)
		} else {
			c.KeepTrainingChat(ctx, day, ref, true)
		}
	})
}

func (c *Component) computerOnline(ctx context.Context) bool {
	machine := c.host.MachineID(ctx)
	if machine == "" {
		return false
	}
	m, ok := c.host.Device(ctx, machine)
	return ok && m.Online
}

// continueChat sends into chat. gone means that chat refused the sentence for good, so a new one may take it.
func (c *Component) continueChat(ctx context.Context, receipts sendReceipts, chat assistantwire.SessionRef, ongoing bool,
	id, text, key string) (out ClaimedDelivery, gone bool, err error) {
	if out, taken, err := c.claimSend(ctx, receipts, key, chat); err != nil || taken {
		return out, false, err
	}
	ctx = context.WithoutCancel(ctx) // once begun it runs to its end, and what it did is recorded
	c.host.UserSpoke(ctx, chat)
	err = c.host.SendText(ctx, chat, text, "health-tell:"+id)
	switch {
	case err == nil:
		return c.delivered(ctx, receipts, key, chat), false, nil
	case !provenUnsent(err) && !chatGone(err, chat.SessionID, ongoing):
		return c.uncertain(ctx, receipts, key, chat, err), false, nil
	}
	if serr := receipts.SettleSend(ctx, receiptID(key), ""); serr != nil {
		return ClaimedDelivery{}, false, serr
	}
	if offline(err) {
		return ClaimedDelivery{}, false, ErrDeliveryWaits
	}
	return ClaimedDelivery{}, chatGone(err, chat.SessionID, ongoing), err
}

// startChat starts a Health conversation with text and points later sentences at it through keep, before its receipt says
// delivered: whoever reads that may send the next words at once. A stop in between leaves the receipt in doubt. The
// conversation's id is its computer's to choose, so the claim names only the computer.
func (c *Component) startChat(ctx context.Context, receipts sendReceipts, text, key string,
	keep func(context.Context, assistantwire.SessionRef)) (ClaimedDelivery, error) {
	target := assistantwire.SessionRef{MachineID: c.host.MachineID(ctx)}
	if out, taken, err := c.claimSend(ctx, receipts, key, target); err != nil || taken {
		return out, err
	}
	ctx = context.WithoutCancel(ctx)
	sess, err := c.host.StartUserSignedIn(ctx, assistantwire.StartParams{Text: text, Space: identity.SpaceHealth,
		MachineID: target.MachineID, Origin: conversationhistory.OriginUser, ClientMsgID: key})
	if err == nil {
		ref := assistantwire.SessionRef{MachineID: sess.MachineID, SessionID: sess.SessionID}
		keep(ctx, ref)
		return c.delivered(ctx, receipts, key, ref), nil
	}
	if !callerror.StartNotSent(err) {
		return c.uncertain(ctx, receipts, key, target, err), nil
	}
	if serr := receipts.SettleSend(ctx, receiptID(key), ""); serr != nil {
		return ClaimedDelivery{}, serr
	}
	if offline(err) {
		return ClaimedDelivery{}, ErrDeliveryWaits
	}
	return ClaimedDelivery{}, err
}

// claimSend takes key for one send into target. taken means another call has it, and out is that call's answer.
func (c *Component) claimSend(ctx context.Context, receipts sendReceipts, key string, target assistantwire.SessionRef) (
	out ClaimedDelivery, taken bool, err error) {
	state, err := receipts.ClaimSend(ctx, receiptID(key), target.MachineID, target.SessionID)
	if err != nil || state == "" {
		return ClaimedDelivery{}, false, err
	}
	return ClaimedDelivery{accepted: state == db.SendStateDelivered, unknown: state != db.SendStateDelivered, deliveryID: key}, true, nil
}

func (c *Component) delivered(ctx context.Context, receipts sendReceipts, key string, ref assistantwire.SessionRef) ClaimedDelivery {
	c.host.NoteReportTurn(ref.SessionID)
	if err := receipts.SettleSend(ctx, receiptID(key), db.SendStateDelivered); err != nil {
		c.host.Logf("health tell: record delivery: %v", err) // the claim stays, so it still cannot go out again
	}
	return ClaimedDelivery{accepted: true, deliveryID: key, machineID: ref.MachineID, sessionID: ref.SessionID}
}

func (c *Component) uncertain(ctx context.Context, receipts sendReceipts, key string, target assistantwire.SessionRef, cause error) ClaimedDelivery {
	c.host.Logf("health tell: delivery is in doubt: %v", cause)
	if err := receipts.SettleSend(ctx, receiptID(key), db.SendStateUnknown); err != nil {
		c.host.Logf("health tell: record uncertain delivery: %v", err)
	}
	return ClaimedDelivery{unknown: true, deliveryID: key, machineID: target.MachineID, sessionID: target.SessionID}
}

// sentBefore answers from key's receipt; found is false when nothing was sent under it. Only the send's own answer makes
// it delivered: Health lists a new conversation before its first words are typed, so seeing one proves nothing.
func (c *Component) sentBefore(ctx context.Context, receipts sendReceipts, key string) (out ClaimedDelivery, found bool, err error) {
	r, found, err := receipts.ReadSendReceipt(ctx, receiptID(key))
	if err != nil || !found {
		return ClaimedDelivery{}, false, err
	}
	delivered := r.State == db.SendStateDelivered
	return ClaimedDelivery{accepted: delivered, unknown: !delivered, deliveryID: key, machineID: r.MachineID, sessionID: r.SessionID, sentAt: r.ClaimedAt}, true, nil
}

// ClaimedReceipt looks key up without sending. Found with accepted false is a send still in doubt; not found means
// that nothing has gone out under it so far.
func (c *Component) ClaimedReceipt(ctx context.Context, key string) (found bool, deliveryID string, accepted bool, at time.Time, err error) {
	receipts, ok := c.host.Store().(sendReceipts)
	if !ok {
		return false, "", false, time.Time{}, errStoreUnavailable
	}
	out, found, err := c.sentBefore(ctx, receipts, key)
	return found, out.deliveryID, out.accepted, out.sentAt, err
}

func offline(err error) bool {
	return errors.Is(err, apierr.ErrOffline) || errors.Is(err, assistantwire.ErrNoDevice)
}

// provenUnsent reports an error that proves nothing was typed, by the order the hub settles its own receipt in: evidence
// of a write or a doubt comes before what the answer says of itself.
func provenUnsent(err error) bool {
	switch apierr.ClassifyDeliveryError(err) {
	case apierr.DeliveryNotReachedTransient:
		return true
	case apierr.DeliveryInDoubt:
		return false
	}
	return callerror.Delivered(err) == "none"
}

// chatGone reports a refusal that chat can never take the sentence: it was deleted, or its computer cannot open it.
func chatGone(err error, session string, ongoing bool) bool {
	if offline(err) || apierr.ClassifyDeliveryError(err) == apierr.DeliveryInDoubt {
		return false
	}
	var refusal *rpc.Error
	return errors.As(err, &refusal) && refusal.Code == "conversation_deleted" ||
		ongoing && errors.Is(err, db.ErrConversationDeleted) || schedule.TaskSourceDefinitelyUnsent(err, session)
}
