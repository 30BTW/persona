package webpublishadapt

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

type splitExtOriginStore struct {
	vals     map[string][]byte
	readErr  error
	writeErr error
}

func (m *splitExtOriginStore) Setting(_ context.Context, key string, dst any) (bool, error) {
	if m.readErr != nil {
		return false, m.readErr
	}
	raw, ok := m.vals[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, dst)
}

func (m *splitExtOriginStore) PutSetting(_ context.Context, key string, value any) error {
	if m.writeErr != nil {
		return m.writeErr
	}
	if m.vals == nil {
		m.vals = map[string][]byte{}
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	m.vals[key] = raw
	return nil
}

func TestExternalAgentOriginStorePendingProvenanceIsImmutableAcrossRetriesAndResumes(t *testing.T) {
	ctx := context.Background()

	t.Run("replay with different extension or role cannot overwrite uncommitted pending creation provenance", func(t *testing.T) {
		st := &splitExtOriginStore{writeErr: errors.New("transient write failure")}
		var book ExternalAgentOriginStore

		// Extension A creates sess-pending, but PutSetting fails transiently so it lands in s.pending.
		if _, err := book.RecordWithResult(ctx, st, nil, "box", assistantwire.AgentExternalOriginParams{
			MachineID: "box",
			SessionID: "sess-pending",
			Role:      assistantwire.AgentExternalRoleExtension,
			Extension: "ext-a",
			Origin:    "lark_agent",
			OriginRef: "ext-a",
			Create:    true,
		}); err == nil {
			t.Fatal("expected initial PutSetting error")
		}
		if len(book.pending) != 1 {
			t.Fatalf("expected 1 pending entry after PutSetting failure, got %d", len(book.pending))
		}

		// Store recovers; Extension B attempts a non-resume RecordWithResult for the same session.
		// Creation provenance from ext-a must remain immutable and flush to durable storage.
		st.writeErr = nil
		res, err := book.RecordWithResult(ctx, st, nil, "box", assistantwire.AgentExternalOriginParams{
			MachineID: "box",
			SessionID: "sess-pending",
			Role:      assistantwire.AgentExternalRoleExtension,
			Extension: "ext-b",
			Origin:    "extension",
			OriginRef: "ext-b",
			Create:    true,
		})
		if err != nil {
			t.Fatalf("second RecordWithResult failed: %v", err)
		}
		if res.Origin != "lark_agent" || res.OriginRef != "ext-a" || res.OpenedBy != "ext-a" {
			t.Fatalf("second write clobbered pending creator provenance: got %+v, want lark_agent/ext-a/ext-a", res)
		}

		var reloaded ExternalAgentOriginStore
		role, ext, external, err := reloaded.Lookup(ctx, st, nil, "box", "sess-pending", nil)
		if err != nil || !external || role != string(assistantwire.AgentExternalRoleExtension) || ext != "ext-a" {
			t.Fatalf("reloaded Lookup = (%q, %q, %v, %v), want (extension, ext-a, true, nil)", role, ext, external, err)
		}
	})

	t.Run("resume flushes pending creation provenance and fails closed while writes stay down", func(t *testing.T) {
		st := &splitExtOriginStore{writeErr: errors.New("db write down")}
		var book ExternalAgentOriginStore

		if _, err := book.RecordWithResult(ctx, st, nil, "box", assistantwire.AgentExternalOriginParams{
			MachineID: "box",
			SessionID: "sess-resume-pending",
			Role:      assistantwire.AgentExternalRoleExtension,
			Extension: "ext-origin",
			Origin:    "lark_agent",
			OriginRef: "ext-origin",
			Create:    true,
		}); err == nil {
			t.Fatal("expected initial PutSetting error")
		}

		// While PutSetting is still failing, a Resume for the pending session must fail closed.
		if res, err := book.RecordWithResult(ctx, st, nil, "box", assistantwire.AgentExternalOriginParams{
			MachineID: "box",
			SessionID: "sess-resume-pending",
			Role:      assistantwire.AgentExternalRoleExtension,
			Extension: "ext-other",
			Resume:    true,
		}); err == nil || res.OpenedBy != "" {
			t.Fatalf("resume while writes still down = (%+v, %v), want empty + error", res, err)
		}

		// Once PutSetting recovers, a Resume flushes the original pending provenance and returns it.
		st.writeErr = nil
		res, err := book.RecordWithResult(ctx, st, nil, "box", assistantwire.AgentExternalOriginParams{
			MachineID: "box",
			SessionID: "sess-resume-pending",
			Role:      assistantwire.AgentExternalRoleScoped,
			Extension: "ext-other",
			Resume:    true,
		})
		if err != nil {
			t.Fatalf("resume after store recovery failed: %v", err)
		}
		if res.Origin != "lark_agent" || res.OriginRef != "ext-origin" || res.OpenedBy != "ext-origin" {
			t.Fatalf("resume after recovery = %+v, want lark_agent/ext-origin/ext-origin", res)
		}

		var reloaded ExternalAgentOriginStore
		role, ext, external, err := reloaded.Lookup(ctx, st, nil, "box", "sess-resume-pending", nil)
		if err != nil || !external || role != string(assistantwire.AgentExternalRoleExtension) || ext != "ext-origin" {
			t.Fatalf("reloaded Lookup = (%q, %q, %v, %v), want (extension, ext-origin, true, nil)", role, ext, external, err)
		}
	})
}

func TestExternalAgentOriginStoreImmutabilityProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ctx := context.Background()
		st := &splitExtOriginStore{}
		var book ExternalAgentOriginStore

		type expected struct {
			role     string
			ext      string
			origin   string
			openedBy string
		}
		firstCreator := map[string]expected{}
		sessions := []string{"s1", "s2", "s3"}
		exts := []string{"ext-a", "ext-b", "ext-c"}

		steps := rapid.IntRange(4, 24).Draw(rt, "steps")
		for range steps {
			sid := rapid.SampledFrom(sessions).Draw(rt, "sid")
			ext := rapid.SampledFrom(exts).Draw(rt, "ext")
			isResume := rapid.Bool().Draw(rt, "resume")
			failWrite := rapid.Bool().Draw(rt, "failWrite")
			role := assistantwire.AgentExternalRoleExtension
			if rapid.IntRange(0, 3).Draw(rt, "role") == 0 {
				role = assistantwire.AgentExternalRoleScoped
			}

			if failWrite {
				st.writeErr = errors.New("write err")
			} else {
				st.writeErr = nil
			}
			origin := ""
			if role == assistantwire.AgentExternalRoleExtension {
				origin = "extension"
			}
			res, err := book.RecordWithResult(ctx, st, nil, "box", assistantwire.AgentExternalOriginParams{
				MachineID: "box",
				SessionID: wireids.SessionID(sid),
				Role:      role,
				Extension: wireids.ExtensionID(ext),
				Origin:    origin,
				OriginRef: ext,
				Create:    !isResume,
				Resume:    isResume,
			})
			prev, seen := firstCreator[sid]
			if !seen {
				if isResume {
					if err != nil || res.OpenedBy != "" || res.Origin != "" {
						rt.Fatalf("resume of unseen session %s returned (%+v, %v)", sid, res, err)
					}
					continue
				}
				opened := ""
				if role == assistantwire.AgentExternalRoleExtension {
					opened = ext
				}
				firstCreator[sid] = expected{role: string(role), ext: ext, origin: origin, openedBy: opened}
				if failWrite && err == nil {
					rt.Fatalf("expected error on failWrite for %s", sid)
				}
				continue
			}

			if failWrite {
				if err == nil && (res.Origin != prev.origin || res.OpenedBy != prev.openedBy) {
					rt.Fatalf("session %s provenance mutated during failWrite: got %+v want %+v", sid, res, prev)
				}
				continue
			}
			if err != nil {
				rt.Fatalf("unexpected error on healthy store for %s: %v", sid, err)
			}
			if res.Origin != prev.origin || res.OpenedBy != prev.openedBy {
				rt.Fatalf("session %s provenance mutated: got %+v want %+v", sid, res, prev)
			}
			gotRole, gotExt, external, lerr := book.Lookup(ctx, st, nil, "box", sid, nil)
			if lerr != nil || !external || gotRole != prev.role || gotExt != prev.ext {
				rt.Fatalf("Lookup(%s) = (%q, %q, %v, %v), want (%q, %q, true, nil)", sid, gotRole, gotExt, external, lerr, prev.role, prev.ext)
			}
		}
	})
}
