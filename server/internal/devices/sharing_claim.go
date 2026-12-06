package devices

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

type shareClaimInspection struct {
	ClaimKind  string
	Snapshot   shareSnapshot
	Candidate  db.SessionShareClaimCandidate
	Credential devicewire.CredentialID
	BindingRev int64
	ID         string
}

const shareClaimObjectKind = "inspection"
const shareClaimKindCandidate = "candidate_claim"

func shareClaimActor(c devicewire.Caller) string {
	return "claim:" + shareActor(c)
}

type shareClaimInspectResponse struct {
	VerificationID      string                          `json:"verification_id"`
	VerificationVersion string                          `json:"verification_version"`
	Incarnation         string                          `json:"incarnation"`
	SourceKind          string                          `json:"source_kind"`
	Complete            bool                            `json:"complete"`
	MessageCount        int                             `json:"message_count"`
	Preview             []devicewire.PublicShareMessage `json:"preview"`
	NextCursor          *string                         `json:"next_cursor"`
	ExpiresAt           time.Time                       `json:"expires_at"`
}

type shareClaimConfirmRequest struct {
	ID        string `json:"verification_id"`
	Version   string `json:"verification_version"`
	Confirmed bool   `json:"confirmed"`
}

type shareClaimConfirmResponse struct {
	OwnerSubject  string `json:"owner_subject"`
	OwnerRevision int64  `json:"owner_revision"`
	Incarnation   string `json:"incarnation"`
	AuditID       string `json:"audit_id"`
}

type shareCatalogDeniedResponse struct {
	CanShare         bool       `json:"can_share"`
	Reason           string     `json:"reason"`
	CanIncludeFuture bool       `json:"can_include_future"`
	CanClaim         bool       `json:"can_claim,omitempty"`
	Messages         []struct{} `json:"messages"`
}

func paramsHaveResume(params json.RawMessage) bool {
	fields, err := decodeUniqueFoldedObject(params)
	if err != nil {
		return true
	}
	raw, ok := jsonFieldFold(fields, "resume_session_id")
	if !ok {
		return false
	}
	var resume string
	if err := json.Unmarshal(raw, &resume); err != nil {
		return true
	}
	return resume != ""
}

func (d *Devices) canClaimSession(ctx context.Context, machine, session string) (devicewire.ShareAuthority, bool) {
	store := d.shareDB()
	c := devicewire.CallerOf(ctx)
	if store == nil || c.Kind != devicewire.CallerKindDevice || c.Issuer == "" || c.OwnerSubject == "" || c.BindingRevision < 1 || c.AdmissionID == "" {
		return devicewire.ShareAuthority{}, false
	}
	if d.isAssistantSession(machine, session) || d.isDerivedMachine(machine) {
		return devicewire.ShareAuthority{}, false
	}
	owner, err := store.SessionShareOwner(ctx, machine, session)
	if err != nil || owner != nil {
		return devicewire.ShareAuthority{}, false
	}
	cand, err := store.SessionShareClaimCandidate(ctx, machine, session)
	if err != nil || cand == nil || cand.Issuer != c.Issuer || cand.CandidateSubject != c.OwnerSubject {
		return devicewire.ShareAuthority{}, false
	}
	a, ok := d.currentShareAuthority(machine)
	if !ok || a.Issuer != cand.Issuer || a.Generation != cand.Generation {
		return devicewire.ShareAuthority{}, false
	}
	if p := devicewire.ShareAuthorityOf(ctx); p.Issuer != "" && p != a {
		return devicewire.ShareAuthority{}, false
	}
	return a, true
}

func (d *Devices) claimCandidateContext(ctx context.Context, machine, session string) (db.SessionShareClaimCandidate, devicewire.ShareAuthority, error) {
	c := devicewire.CallerOf(ctx)
	owner, err := d.shareDB().SessionShareOwner(ctx, machine, session)
	if err != nil {
		return db.SessionShareClaimCandidate{}, devicewire.ShareAuthority{}, err
	}
	if owner != nil {
		if ownerMatches(c, *owner) {
			return db.SessionShareClaimCandidate{}, devicewire.ShareAuthority{}, shareFail("ownership_conflict")
		}
		return db.SessionShareClaimCandidate{}, devicewire.ShareAuthority{}, shareMissing()
	}
	cand, err := d.shareDB().SessionShareClaimCandidate(ctx, machine, session)
	if err != nil {
		return db.SessionShareClaimCandidate{}, devicewire.ShareAuthority{}, err
	}
	if cand == nil || cand.Issuer != c.Issuer || cand.CandidateSubject != c.OwnerSubject {
		return db.SessionShareClaimCandidate{}, devicewire.ShareAuthority{}, shareMissing()
	}
	if d.isAssistantSession(machine, session) {
		return db.SessionShareClaimCandidate{}, devicewire.ShareAuthority{}, shareFail("source_unsupported")
	}
	if d.isDerivedMachine(machine) {
		return db.SessionShareClaimCandidate{}, devicewire.ShareAuthority{}, shareFail("mesh_machine_unsupported")
	}
	a, ok := d.currentShareAuthority(machine)
	if !ok || a.Issuer != cand.Issuer || a.Generation != cand.Generation {
		return db.SessionShareClaimCandidate{}, devicewire.ShareAuthority{}, shareFail("authority_unavailable")
	}
	if p := devicewire.ShareAuthorityOf(ctx); p.Issuer != "" && p != a {
		return db.SessionShareClaimCandidate{}, devicewire.ShareAuthority{}, shareFail("authority_unavailable")
	}
	return *cand, a, nil
}

func (d *Devices) shareClaimInspect(w http.ResponseWriter, r *http.Request) error {
	c := devicewire.CallerOf(r.Context())
	machine, session := r.PathValue("mid"), r.PathValue("sid")
	cand, a, err := d.claimCandidateContext(r.Context(), machine, session)
	if err != nil {
		return err
	}
	actor := shareClaimActor(c)
	id := r.URL.Query().Get("verification_id")
	var snap shareSnapshot
	if id == "" {
		if r.URL.Query().Get("cursor") != "" {
			return shareFault{400, "invalid_request"}
		}
		// Non-empty Subject forces Inspect=false in projectShare so the node
		// strictly verifies the session's current incarnation matches cand.Incarnation.
		o := db.SessionShareOwnership{
			Machine:     machine,
			SessionID:   session,
			Issuer:      cand.Issuer,
			Subject:     cand.CandidateSubject,
			Generation:  cand.Generation,
			Incarnation: cand.Incarnation,
		}
		p, err := d.projectShare(r.Context(), o, nil)
		if err != nil {
			return err
		}
		if p.Frontier.Incarnation != cand.Incarnation {
			return shareFail("source_changed")
		}
		id = rand.Text()
		snap = shareSnapshot{
			Machine:    machine,
			Session:    session,
			Owner:      o,
			Authority:  a,
			Projection: p,
			Expires:    time.Now().UTC().Add(5 * time.Minute),
		}
		snap.Version = shareValueHash(snap)
	}
	var resp shareClaimInspectResponse
	err = d.shareDB().ShareTransaction(r.Context(), func(t *db.ShareTx) error {
		if snap.Version == "" {
			var insp shareClaimInspection
			if err := t.Object(id, shareClaimObjectKind, actor, &insp); err != nil {
				return shareFail("inspection_changed")
			}
			if insp.ClaimKind != shareClaimKindCandidate || insp.Snapshot.Machine != machine || insp.Snapshot.Session != session ||
				insp.Candidate != cand || insp.Credential != c.CredentialID || insp.BindingRev != c.BindingRevision {
				return shareFail("inspection_changed")
			}
			if insp.Snapshot.Authority != a {
				return shareFail("authority_unavailable")
			}
			snap = insp.Snapshot
		} else {
			insp := shareClaimInspection{
				ClaimKind:  shareClaimKindCandidate,
				Snapshot:   snap,
				Candidate:  cand,
				Credential: c.CredentialID,
				BindingRev: c.BindingRevision,
				ID:         id,
			}
			if err := t.PutObject(id, shareClaimObjectKind, actor, snap.Expires, insp); err != nil {
				return err
			}
		}
		page, next, err := sharePage(t, r, actor, id, snap.Version, sharePublic(snap.Projection.Messages, false, id))
		if err != nil {
			return err
		}
		resp = shareClaimInspectResponse{
			VerificationID:      id,
			VerificationVersion: snap.Version,
			Incarnation:         cand.Incarnation,
			SourceKind:          snap.Projection.Frontier.Adapter,
			Complete:            true,
			MessageCount:        len(snap.Projection.Messages),
			Preview:             page,
			NextCursor:          next,
			ExpiresAt:           snap.Expires,
		}
		return nil
	})
	if err != nil {
		return err
	}
	shareReport(w, a)
	return shareEncode(w, resp)
}

func (d *Devices) shareClaimConfirm(w http.ResponseWriter, r *http.Request) error {
	var req shareClaimConfirmRequest
	if err := shareJSON(w, r, &req); err != nil {
		return err
	}
	if !req.Confirmed || req.ID == "" || req.Version == "" {
		return shareFault{400, "invalid_request"}
	}
	c := devicewire.CallerOf(r.Context())
	machine, session := r.PathValue("mid"), r.PathValue("sid")
	cand, a, err := d.claimCandidateContext(r.Context(), machine, session)
	if err != nil {
		return err
	}
	actor := shareClaimActor(c)
	var insp shareClaimInspection
	err = d.shareDB().ShareTransaction(r.Context(), func(t *db.ShareTx) error {
		return t.Object(req.ID, shareClaimObjectKind, actor, &insp)
	})
	if err != nil {
		return shareFail("inspection_changed")
	}
	snap := insp.Snapshot
	if insp.ClaimKind != shareClaimKindCandidate || snap.Version != req.Version || snap.Machine != machine || snap.Session != session ||
		insp.Candidate != cand || insp.Credential != c.CredentialID || insp.BindingRev != c.BindingRevision {
		return shareFail("inspection_changed")
	}
	if snap.Authority != a {
		return shareFail("authority_unavailable")
	}
	p, err := d.projectShare(r.Context(), snap.Owner, &snap.Projection.Frontier)
	if err != nil {
		var f shareFault
		if errors.As(err, &f) {
			switch f.code {
			case "source_changed", "source_unsupported", "source_incomplete", "source_limit", proto.CodeNodeOutdated, devicewire.CodeMachineOffline, "mesh_machine_unsupported", "manager_unsupported", "authority_unavailable":
				return err
			}
		}
		return shareFail("inspection_changed")
	}
	if p.Frontier.Incarnation != cand.Incarnation {
		return shareFail("source_changed")
	}
	if shareValueHash(p) != shareValueHash(snap.Projection) {
		return shareFail("inspection_changed")
	}
	o, err := d.shareDB().ConfirmSessionClaim(r.Context(), machine, session, c, a, cand.Incarnation, shareValueHash(p.Frontier))
	if err != nil {
		switch {
		case errors.Is(err, db.ErrEnrollmentConflict):
			return shareFail("ownership_conflict")
		case errors.Is(err, db.ErrClaimNotFound):
			return shareMissing()
		case errors.Is(err, db.ErrClaimChanged):
			return shareFail("inspection_changed")
		default:
			return err
		}
	}
	shareReport(w, a)
	return shareEncode(w, shareClaimConfirmResponse{
		OwnerSubject:  o.Subject,
		OwnerRevision: o.Revision,
		Incarnation:   o.Incarnation,
		AuditID:       o.AuditID,
	})
}
