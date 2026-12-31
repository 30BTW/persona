package larkxdm

import (
	"cmp"
	"context"
	"maps"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// piStartRoute classifies new starts. Only the web companion hosts assistant conversations.
func piStartRoute(method, launcher string) bool {
	return method == assistantwire.DeviceSessionStart && (launcher == "pi" || launcher == "pi-web") ||
		method == assistantwire.DeviceAssistantSend && launcher == "pi-web"
}

func piLauncher(p map[string]any) bool {
	return p["launcher"] == "pi" || p["launcher"] == "pi-web"
}

// reservePi checks the placeholder against both books under the same lock.
// A saved visitor entry is itself a permanent reservation.
func (b *visitorStarts) reservePi(ctx context.Context, h Host, root, id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.load(ctx, h) != nil || b.readOwners(h) != nil {
		return ErrOwnershipUnavailable
	}
	now := time.Now()
	if reserved, _ := b.isReservedLocked(now, id); reserved || b.isNoRetryLocked(id) || b.visitorOwnsIDLocked(id) {
		return ErrOwnershipUnavailable
	}
	if err := b.commitBooksLocked(ctx, h, root, id, now, []string{id}, true, "", ""); err != nil {
		return refusedAs(ErrOwnershipUnavailable.Code, "a visitor's start is kept as theirs before it is made, and it could not be (%v); nothing was started", err)
	}
	return nil
}

// piFailure is err, why a visitor's Pi start failed, for its caller. The private chat's own (dm) is told as it is: a
// computer that is offline or slow has refused nothing. An Agent's or another conversation's is a definite refusal (what)
// under err's code when that is one: a failure whose outcome is unknown would have its caller look for a session created
// lately in the same directory, which may be the owner's.
func piFailure(dm bool, err error, what string) error {
	if dm {
		return err
	}
	code := refusalCode(err)
	if startRefusalKey(code) == "" {
		code = codeVisitorUnconfirmed
	}
	return refusedAs(code, "%s (%v)", what, err)
}

// piMade is why a Pi session that was made did not get its first input. It is that input's error: a computer that went
// away before it was sent did make the session, so the start is not one that never reached it (callerror.StartNotSent).
type piMade struct{ error }

func (e piMade) Unwrap() error        { return e.error }
func (e piMade) Is(target error) bool { return target == rpc.ErrDropped }

// PrepareVisitorStart withholds all first-turn input from a Pi start. The disk
// companion creates a session and the live extension can ask for its tools on a
// different connection. Neither needs to guess which pending start it belongs to.
func (*Service) PrepareVisitorStart(root string, params any) any {
	p, _ := params.(map[string]any)
	if root == "" || !piLauncher(p) {
		return params
	}
	start := maps.Clone(p)
	for _, key := range []string{"text", "prompt", "images", "task_instructions", "task_attachments", "client_msg_id"} {
		delete(start, key)
	}
	return start
}

// sendPiInput runs only after both sides hold the visitor mark under the actual
// ID. Bind the active DM before tool discovery, never a conversation it opens.
func (s *Service) sendPiInput(ctx context.Context, machine, method, root, given, id string, p map[string]any) (err error) {
	text, _ := p["prompt"].(string)
	if method == assistantwire.DeviceAssistantSend {
		text, _ = p["text"].(string)
		if given == root {
			undo, bindErr := s.bindPiDM(ctx, machine, given, id)
			if bindErr != nil {
				return bindErr
			}
			defer func() {
				if err != nil {
					undo()
				}
			}()
		}
	} else {
		for _, key := range []string{"task_instructions", "task_attachments"} {
			if extra, _ := p[key].(string); strings.TrimSpace(extra) != "" {
				text = strings.TrimSpace(text) + "\n\n" + extra
			}
		}
	}
	images, _ := p["images"].([]proto.Image)
	if strings.TrimSpace(text) == "" && len(images) == 0 {
		return nil
	}
	clientID, _ := p["client_msg_id"].(string)
	return s.host.SendOnce(ctx, machine, map[string]any{"session_id": id, "text": text, "images": images, "client_msg_id": cmp.Or(clientID, "visitor:"+given)})
}

func (s *Service) bindPiDM(ctx context.Context, machine, given, id string) (func(), error) {
	b := s.larkxDMBook()
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.load(ctx, s.host); err != nil {
		return nil, RecordsUnavailable(err)
	}
	for key, rec := range b.records {
		if rec != nil && rec.FullSession && rec.SessionID == given && rec.MachineID == machine && rec.State == stateAsked && !rec.Started {
			rec.SessionID = id
			if err := b.save(ctx, s.host); err != nil {
				rec.SessionID = given
				return nil, RecordsUnavailable(err)
			}
			request := rec.RequestID
			return func() {
				b.mu.Lock()
				defer b.mu.Unlock()
				if b.records[key] == rec && rec.RequestID == request && rec.SessionID == id && rec.State == stateAsked && !rec.Started {
					rec.SessionID = given
					if err := b.save(ctx, s.host); err != nil {
						s.host.Logf("larkx dm: could not roll back Pi reply target: %v", err)
					}
				}
			}, nil
		}
	}
	return nil, ErrOwnershipUnavailable
}
