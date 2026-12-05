package hub

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// webBundleOwnerAdmission binds one live HTTP request to the manager's one
// storage call. The relay only carries the opaque proof. A manager cannot
// substitute another owner, operation, page, revision or digest.
type webBundleOwnerAdmission struct {
	caller   devicewire.Caller
	ref      extwire.PageSnapshotRef
	op       extwire.WebBundleOperation
	intent   extwire.WebBundleIntent
	reviewer *extwire.WebBundleReviewerSelection
}

type webBundleOwnerProofKey struct{}

func webBundleOwnerProofOf(ctx context.Context) string {
	proof, _ := ctx.Value(webBundleOwnerProofKey{}).(string)
	return proof
}

func (h *Hub) isWebBundleOwnerRoute(r *http.Request) bool {
	if h.apiMux == nil || !strings.Contains(r.URL.Path, "/web-bundles/") {
		return false
	}
	_, pattern := h.apiMux.Handler(r)
	return extwire.WebBundleRoute(pattern) != ""
}

func refuseWebBundleOwner(w http.ResponseWriter) {
	writeErrCode(w, http.StatusForbidden, extwire.CodeWebBundleOwner, i18n.Err("web-bundle.owner_required"))
}

func (h *Hub) admitWebBundleOwner(r *http.Request) (devicewire.Caller, error) {
	p, authenticated := r.Context().Value(principalKey{}).(principal)
	tok, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	issuer := h.hubID()
	if !authenticated || p.Role != roleFull || !bearer || tok == "" || issuer == "" || h.isMember() {
		return devicewire.Caller{}, db.ErrOwnerAdmission
	}
	var hash string
	switch {
	case p.registeredDevice && p.ID != "":
		hash = hashToken(tok)
	case p.ID == "" && h.cfg.Token != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(h.cfg.Token)) == 1:
		// The Hub token has no device ID. Its rights depend on enrollment at the Hub.
	default:
		return devicewire.Caller{}, db.ErrOwnerAdmission
	}
	s, err := h.webBundleLedger()
	if err != nil {
		return devicewire.Caller{}, err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	return s.AdmitWebBundleOwner(ctx, issuer, devicewire.CredentialID(p.ID), hash)
}

func (h *Hub) relayWebBundleOwner(w http.ResponseWriter, r *http.Request, op extwire.WebBundleOperation) {
	caller, err := h.admitWebBundleOwner(r)
	if err != nil {
		refuseWebBundleOwner(w)
		return
	}
	ctx := r.Context()
	manager, ok := h.owner(w, r, h.byRequest)
	if !ok {
		return
	}
	a := webBundleOwnerAdmission{caller: caller, op: op, ref: extwire.PageSnapshotRef{
		Owner: caller.OwnerSubject, Manager: manager, ExtensionID: wireids.ExtensionID(r.PathValue("id")), PageID: extwire.WebBundlePageID(r.PathValue("page")),
	}}
	if !a.ref.Valid() || r.URL.Query().Has("reviewer_session_id") || !admitWebBundleRequest(w, r, &a) {
		writeErr(w, http.StatusBadRequest, i18n.Err("web-bundle.invalid_request"))
		return
	}
	proof := rand.Text()
	h.ext.webBundleOwnerProofs.Store(proof, a)
	defer h.ext.webBundleOwnerProofs.Delete(proof)
	h.relayTo(w, r.WithContext(context.WithValue(ctx, webBundleOwnerProofKey{}, proof)), false, manager)
}

func admitWebBundleRequest(w http.ResponseWriter, r *http.Request, a *webBundleOwnerAdmission) bool {
	switch a.op {
	case extwire.WebBundleQuery, extwire.WebBundleInvoke:
		return true
	case extwire.WebBundleServe:
		a.intent.Digest = extwire.PageDigest(r.URL.Query().Get("digest"))
		return a.intent.Digest.Valid()
	case extwire.WebBundleReview:
		return readWebBundleReviewRequest(w, r, a)
	default:
		return readWebBundleIntent(w, r, &a.intent)
	}
}

func readWebBundleReviewRequest(w http.ResponseWriter, r *http.Request, a *webBundleOwnerAdmission) bool {
	body := http.MaxBytesReader(w, r.Body, 4096)
	defer body.Close()
	raw, err := io.ReadAll(body)
	if err != nil {
		return false
	}
	r.Body, r.ContentLength, r.TransferEncoding = http.NoBody, 0, nil
	if len(bytes.TrimSpace(raw)) == 0 {
		return true
	}
	var request *extwire.WebBundleReviewRequest
	if jsonv2.Unmarshal(raw, &request, jsonv2.RejectUnknownMembers(true)) != nil || request == nil ||
		request.WebBundleIntent != (extwire.WebBundleIntent{}) && (request.PageRevision == "" || !request.Digest.Valid()) {
		return false
	}
	a.intent, a.reviewer = request.WebBundleIntent, request.Reviewer
	if a.reviewer != nil {
		// The manager receives only the selection. The proof retains the page
		// binding and prevents an older manager from silently ignoring the choice.
		forward, _ := json.Marshal(a.reviewer)
		r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(forward)), int64(len(forward))
	}
	return true
}

func readWebBundleIntent(w http.ResponseWriter, r *http.Request, intent *extwire.WebBundleIntent) bool {
	body := http.MaxBytesReader(w, r.Body, 4096)
	defer body.Close()
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	ok := dec.Decode(intent) == nil && dec.Decode(new(any)) == io.EOF && intent.PageRevision != "" && intent.Digest.Valid()
	// The app's input ends at the Hub. The manager receives its proof instead.
	r.Body = http.NoBody
	r.ContentLength = 0
	r.TransferEncoding = nil
	return ok
}

type webBundleLedger interface {
	AdmitWebBundleOwner(context.Context, string, devicewire.CredentialID, string) (devicewire.Caller, error)
	PruneWebBundleInstallation(context.Context, string, extwire.WebBundleInstallation) ([]extwire.WebBundleGrantID, error)
	WebBundleOwnerCommand(context.Context, devicewire.Caller, extwire.PageSnapshotRef, *extwire.PageSnapshot, extwire.WebBundleOperation, extwire.WebBundleIntent, wireids.MachineID) (extwire.WebBundleOwnerReply, extwire.WebBundleGrantID, error)
	FinishWebBundleReview(context.Context, extwire.WebBundleReviewCompletion) error
	CheckWebBundleUse(context.Context, extwire.WebBundleUse) error
}

func (h *Hub) webBundleLedger() (webBundleLedger, error) {
	if s, ok := h.store.(webBundleLedger); ok {
		return s, nil
	}
	return nil, i18n.Err("web-bundle.unavailable")
}

func init() {
	handleTypedBus(extwire.WebBundlePruneMethod, "custom Web page: ", (*Hub).busWebBundlePrune)
	handleTypedBus(extwire.WebBundleOwnerMethod, "custom Web page: ", (*Hub).busWebBundleOwner)
	handleTypedBus(extwire.WebBundleFinishMethod, "custom Web page: ", (*Hub).busWebBundleFinish)
	handleTypedBus(extwire.WebBundleUseMethod, "custom Web page: ", (*Hub).busWebBundleUse)
}

func (h *Hub) busWebBundlePrune(ctx context.Context, c *busConn, p extwire.WebBundleInstallation) (buswire.None, error) {
	s, err := h.webBundleLedger()
	if err != nil {
		return buswire.None{}, err
	}
	manager := c.managerID()
	revoked, err := s.PruneWebBundleInstallation(ctx, manager, p)
	if err == nil {
		for _, grant := range revoked {
			h.webBundleGrantRevoked(manager, grant)
		}
	}
	return buswire.None{}, webBundleBusError(err)
}

func webBundleBusError(err error) error {
	switch {
	case errors.Is(err, db.ErrOwnerAdmission):
		return &rpc.Error{Code: extwire.CodeWebBundleOwner, Message: "an enrolled owner device is required"}
	case errors.Is(err, db.ErrWebBundleNotFound):
		return &rpc.Error{Code: extwire.CodeWebBundleNotFound, Message: err.Error()}
	case errors.Is(err, db.ErrWebBundleStale):
		return &rpc.Error{Code: extwire.CodeWebBundleStale, Message: err.Error()}
	case errors.Is(err, db.ErrWebBundleNoPass):
		return &rpc.Error{Code: extwire.CodeWebBundleNeedsPass, Message: err.Error()}
	default:
		return err
	}
}

func (h *Hub) busWebBundleOwner(ctx context.Context, c *busConn, p extwire.WebBundleOwnerCommand) (extwire.WebBundleOwnerReply, error) {
	manager := c.managerID()
	v, ok := h.ext.webBundleOwnerProofs.Load(p.Proof)
	if h.isMember() || !ok || v.(webBundleOwnerAdmission).ref.Manager != manager || !h.ext.webBundleOwnerProofs.CompareAndDelete(p.Proof, v) {
		return extwire.WebBundleOwnerReply{}, webBundleBusError(db.ErrOwnerAdmission)
	}
	a := v.(webBundleOwnerAdmission)
	s, err := h.webBundleLedger()
	if err != nil {
		return extwire.WebBundleOwnerReply{}, err
	}
	var current *extwire.PageSnapshot
	if p.Current != nil {
		bound, ok := p.Current.ForOwner(a.ref)
		if !ok {
			return extwire.WebBundleOwnerReply{}, webBundleBusError(db.ErrOwnerAdmission)
		}
		current = &bound
	}
	if current != nil && a.op == extwire.WebBundleReview {
		machine := string(p.MachineID)
		if !sameWebBundleReviewer(a.reviewer, p.Reviewer) || p.RunOnManager != (machine == "") ||
			machine != "" && !h.webBundleReviewMachineTrusted(manager, machine) {
			return extwire.WebBundleOwnerReply{}, &rpc.Error{Code: string(extwire.ReviewUnavailable), Message: "the isolated reviewer is unavailable"}
		}
	}
	out, revoked, err := s.WebBundleOwnerCommand(ctx, a.caller, a.ref, current, a.op, a.intent, p.MachineID)
	if err == nil || errors.Is(err, db.ErrWebBundleStale) {
		out.RevokedGrant = revoked
		h.webBundleGrantRevoked(manager, revoked)
	}
	return out, webBundleBusError(err)
}

func sameWebBundleReviewer(want, got *extwire.WebBundleReviewerSelection) bool {
	if want == nil || got == nil {
		return want == got
	}
	return *want == *got
}

func (h *Hub) webBundleReviewMachineTrusted(manager, machine string) bool {
	return h.machineByID(machine) != nil && h.machineOwner(machine) == manager && !h.machineUntrusted(machine)
}

func (h *Hub) busWebBundleFinish(ctx context.Context, c *busConn, p extwire.WebBundleReviewCompletion) (buswire.None, error) {
	if c.managerID() != p.Binding.Identity.Manager {
		return buswire.None{}, webBundleBusError(db.ErrOwnerAdmission)
	}
	s, err := h.webBundleLedger()
	if err != nil {
		return buswire.None{}, err
	}
	// A manager-local review has no node to recheck. The ledger still requires
	// an exact match, including the empty machine ID of the admitted job.
	if machine := string(p.Binding.MachineID); p.Result.Verdict == extwire.WebBundlePass && machine != "" && !h.webBundleReviewMachineTrusted(c.managerID(), machine) {
		p.Result = extwire.IncompleteWebBundleReview(extwire.ReviewUnavailable)
	}
	return buswire.None{}, webBundleBusError(s.FinishWebBundleReview(ctx, p))
}

func (h *Hub) busWebBundleUse(ctx context.Context, c *busConn, p extwire.WebBundleUse) (buswire.None, error) {
	if h.isMember() || c.managerID() != p.Identity.Manager {
		return buswire.None{}, webBundleBusError(db.ErrOwnerAdmission)
	}
	s, err := h.webBundleLedger()
	if err != nil {
		return buswire.None{}, err
	}
	return buswire.None{}, webBundleBusError(s.CheckWebBundleUse(ctx, p))
}

func (h *Hub) webBundleGrantRevoked(manager string, grant extwire.WebBundleGrantID) {
	if grant != "" {
		event := extwire.WebBundleRevokedEvent{Type: extwire.EventWebBundleGrantRevoked, Manager: manager, GrantID: grant}
		topic := string(event.Type)
		_ = h.notifyBus(manager, topic, grant)
		raw, _ := json.Marshal(event)
		h.broadcastRaw(topic, raw)
	}
}
