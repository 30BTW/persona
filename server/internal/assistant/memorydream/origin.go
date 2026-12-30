package memorydream

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// originBlocked is the style pass's fail-closed source isolation: the session must be on the owner's own
// assistant computer and positively verified as personal, not a guest's, an extension's or a Lark agent's, in no
// space, not Just me, with no info tag pending, no excluded Inbox item as its origin, no to-do tied to it in a
// space or isolated, and no sensitive conversation category. The machine/personal-space composition lives here;
// the Inbox, information-category and to-do visibility rules are other owners' results from the Host.
func (c *Component) originBlocked(
	ctx context.Context,
	b Binding,
	machine, session string,
	vis *assistantwire.InboxVisibilityConfig,
	devices []assistantwire.Device,
) bool {
	cfgMachine, mainRoute, direction := b.originMachines(ctx)
	if !b.same(machine, cfgMachine) {
		return true
	}
	guest, kind, ref, untrusted, waiting, inboxExcluded := c.host.OriginRecord(ctx, session, vis)
	if guest {
		return true
	}
	if untrusted {
		return true
	}
	if kind == conversationhistory.OriginInbox && ref != "" && inboxExcluded {
		return true
	}
	if waiting {
		return true
	}

	selfSpace, cwd, dirMachine := c.host.OriginSpace(ctx, session, direction)
	if selfSpace != "" {
		return true
	}
	verifiedPersonal := false
	if cwd != "" {
		if runSpace(proto.Session{Cwd: cwd}) != "" {
			return true
		}
		verifiedPersonal = true
	}
	noted, notedErr := c.host.ReadNotedSpaces(ctx, []string{session})
	if notedErr != nil {
		return true
	}
	if sp, ok := noted[session]; ok {
		if sp != "" {
			return true
		}
		verifiedPersonal = true
	}

	seenMachines := map[string]bool{}
	checkMachine := func(mid string) bool {
		mid = b.canonicalMachine(mid)
		if mid == "" || seenMachines[mid] {
			return false
		}
		seenMachines[mid] = true
		if c.host.JustMeNow(mid, session) {
			return true
		}
		if row, ok, offline, deletedSpace, deleted, delErr := c.host.OriginMachineRow(ctx, mid, session); ok {
			if spaceOf(row) != "" || runSpace(row) != "" {
				return true
			}
			if !(offline && row.Space == "" && row.Cwd == "") &&
				!(row.Status == proto.StatusOffline && row.Space == "" && row.Cwd == "") {
				verifiedPersonal = true
			}
			// The root skipped the deletion read because the row already named a space; that branch returned
			// above, so here delErr/deleted carry the real record.
			if delErr != nil || (deleted && deletedSpace != "") {
				return true
			} else if deleted {
				verifiedPersonal = true
			}
		} else if delErr != nil || (deleted && deletedSpace != "") {
			return true
		} else if deleted {
			verifiedPersonal = true
		}
		return false
	}
	if checkMachine(machine) || checkMachine(cfgMachine) || checkMachine(mainRoute) || checkMachine(dirMachine) {
		return true
	}
	for _, d := range devices {
		if checkMachine(d.ID) {
			return true
		}
	}
	if !verifiedPersonal {
		// Fail closed whenever no authoritative source confirms personal space "".
		return true
	}
	categoriesBlocked, todoSpace, todosBlocked, err := c.host.OriginPolicy(ctx, session)
	if err != nil {
		return true
	}
	return categoriesBlocked || strings.TrimSpace(todoSpace) != "" || todosBlocked
}

// kbWriteAllowed is the style pass's gate before text may become part of the knowledge base: the write check the
// request carries, the session's pending info tag and space, and the text's own info tag, failing closed.
func (c *Component) kbWriteAllowed(ctx context.Context, text, session string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	if check := kb.WriteCheckOf(ctx); check != nil {
		if err := check(text); err != nil {
			return false
		}
	}
	deniesWrite, redacts, timedOut, waiting, space := c.host.KBWriteFacts(ctx, text, session)
	if waiting || space != "" {
		return false
	}
	// Background dreaming fails closed when info.tag fails or times out, rather than writing untagged content
	// into the knowledge base.
	if timedOut {
		return false
	}
	return !deniesWrite && !redacts
}
