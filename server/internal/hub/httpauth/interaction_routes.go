package httpauth

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/federation/voice"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// InteractionRoutesDeps binds the seven interaction and session-seen relay routes to the hub
// root. The root supplies the principal, card lookups and gates, the owner-submission proof and
// the manager forwarding; this file owns registration, body limits and decoding, option mapping,
// error codes and response framing. Exported alias over the unexported record keeps the
// application layer at zero app-exported-record growth.
type InteractionRoutesDeps = interactionRoutesDeps

type interactionRoutesDeps struct {
	// WithoutTerminalControls rejects extension/scoped terminal control characters before the
	// route runs.
	WithoutTerminalControls func(next http.HandlerFunc) http.HandlerFunc
	// WithNormalizedDisplayMirror makes an authoritative display id part of the request before
	// an operation receipt hashes its path.
	WithNormalizedDisplayMirror func(next http.HandlerFunc) http.HandlerFunc
	// WithClientOp applies the durable operation receipt for the named operation.
	WithClientOp func(kind string, next http.HandlerFunc) http.HandlerFunc
	// WithReplyReceipt gives body-only clients the same durable receipt as client ops.
	WithReplyReceipt func(kind string, next http.HandlerFunc) http.HandlerFunc
	// PostSeen is the root's extension-controllable, machine-bound mark-seen handler.
	PostSeen http.HandlerFunc

	// Principal reads the request credential's role from its context (the root defaults to full
	// for direct handler calls).
	Principal func(r *http.Request) Principal

	// Spoken reports whether voice made the request, whose body is body.
	Spoken func(r *http.Request, body []byte) bool
	// HandoffGate validates a hand-off/secret-run card answer and returns the request carrying
	// the approver, or false after answering the refusal.
	HandoffGate func(w http.ResponseWriter, r *http.Request, id string, res proto.Resolution) (*http.Request, bool)
	// ArtifactInteractionGate handles an artifact draft's card itself; true means it answered.
	ArtifactInteractionGate func(w http.ResponseWriter, r *http.Request, id string, res proto.Resolution) bool
	// AnswerOnly reports an answer-only (watch) credential.
	AnswerOnly func(r *http.Request) bool
	// AnswerMayResolve reports whether a resolution only presses a card's own choice.
	AnswerMayResolve func(res proto.Resolution) bool
	// PicksFreeText reports whether the answer picks a card's free-text field.
	PicksFreeText func(id string, res proto.Resolution) bool

	// PendingInteraction returns the currently held pending card.
	PendingInteraction func(id string) (proto.Interaction, bool)
	// ScopedQuestion reports whether a card is a question a scoped credential may answer.
	ScopedQuestion func(ix proto.Interaction) bool
	// ScopedPermissionDenied writes the scoped-credential refusal.
	ScopedPermissionDenied func(w http.ResponseWriter, scope string)
	// PendingCardHiddenFromExtensions reports a pending card an extension token may not act on.
	PendingCardHiddenFromExtensions func(id string) (proto.Interaction, bool)
	// ActionCardHiddenFromExtensions reports whether an extension action on the card is hidden.
	ActionCardHiddenFromExtensions func(ix proto.Interaction) bool
	// ExtensionResolveRefused explains why an extension token may not answer the card, with the
	// permission mode and the card's machine and session.
	ExtensionResolveRefused func(r *http.Request, id string, res proto.Resolution) (why, mode, mid, sid string)
	// RefuseExtensionMode records and writes the extension mode-change refusal.
	RefuseExtensionMode func(w http.ResponseWriter, r *http.Request, mid, sid, mode, why string)

	// CaptureOwnerAnswer admits the owner answer submission and returns the request to forward.
	CaptureOwnerAnswer func(r *http.Request) *http.Request
	// CaptureClarificationProof runs the owner-submission admission for a clarification. For a
	// verified submission it completes an empty client_msg_id in body, validates the proof and
	// issues the one-time token; the returned request carries the token when issued. An
	// unverified submission leaves both request and body unchanged.
	CaptureClarificationProof func(r *http.Request, text string, question assistantwire.ClarificationProof, manager string, body []byte) (out *http.Request, forwardedBody []byte)

	// ForwardByInteraction forwards to the manager owning the pending interaction.
	ForwardByInteraction func(w http.ResponseWriter, r *http.Request)
	// ForwardByRequest forwards to the manager the request names.
	ForwardByRequest func(w http.ResponseWriter, r *http.Request)
	// Owner resolves the manager with by and writes the routing error when it cannot.
	Owner func(w http.ResponseWriter, r *http.Request, by func(*http.Request) (string, error)) (string, bool)
	// ExtensionsOwn bounds an extension token to its own manager.
	ExtensionsOwn func(r *http.Request, owner string) (string, error)
	// ForwardSendRecorded forwards with uncertain-delivery preservation and records the manager
	// response (status, headers and body) for the choose handler.
	ForwardSendRecorded func(r *http.Request, manager string) (status int, header http.Header, body []byte)

	// RequestHasElicitation reports whether the request's connection declared elicitation support.
	RequestHasElicitation func(r *http.Request) bool
	// RequestLang is the request's response language for localized refusal text.
	RequestLang func(r *http.Request) i18n.Lang

	// AskQuestion reads the card's choice question and its revision.
	AskQuestion func(ix proto.Interaction) (proto.Question, bool)
	// AskRev is the card's question revision token.
	AskRev func(q proto.Question) string
}

const (
	interactionRoleExtension = "extension"
)

// ChooseNotPendingCode and ChooseAskChangedCode are the choose conflict codes; the root keeps
// same-valued aliases for its white-box tests (choose_test.go).
const (
	ChooseNotPendingCode = "not_pending"
	ChooseAskChangedCode = "ask_changed"
)

// interactionUnknownCard is the localized 404 the root gives a card an extension token may not
// see, the same answer its read routes give.
var interactionUnknownCard = i18n.Err("hub-deleted_sessions.unknown")

// RegisterInteractionRoutes mounts the seven interaction/session-seen routes on the protected
// app api mux, at the same point in registerAPIRoutes as the old h.fleetRoutesRelayed registrar.
func RegisterInteractionRoutes(api *http.ServeMux, d InteractionRoutesDeps) {
	api.HandleFunc("POST /api/v1/interactions/{id}/resolve", d.WithoutTerminalControls(d.WithNormalizedDisplayMirror(d.WithClientOp("resolve", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil {
			writeBodyErr(w, err, err)
			return
		}
		var res proto.Resolution
		if err := json.Unmarshal(body, &res); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		if ix, pending := d.PendingInteraction(r.PathValue("id")); voice.NeedsGesture(ix, pending, res) && d.Spoken(r, body) {
			writeErrCode(w, http.StatusForbidden, voice.CodeGestureRequired, voice.ErrGestureRequired)
			return
		}
		r, ok := d.HandoffGate(w, r, r.PathValue("id"), res) // who may approve a hand-off card (secret_handoff.go)
		if !ok {
			return
		}
		if d.ArtifactInteractionGate(w, r, r.PathValue("id"), res) {
			return
		}
		if d.AnswerOnly(r) && (!d.AnswerMayResolve(res) || d.PicksFreeText(r.PathValue("id"), res)) {
			writeErr(w, http.StatusForbidden, errors.New("this device can only answer with a card's own choices"))
			return
		}
		pr := d.Principal(r)
		if pr.Role == tokenRoleScoped {
			ix, pending := d.PendingInteraction(r.PathValue("id"))
			if !pending || !d.ScopedQuestion(ix) || res.Approve != nil || res.Allow != nil || res.Mode != "" || res.Always || res.AlwaysAllow != nil || len(res.Keys) > 0 || len(res.PreKeys) > 0 {
				d.ScopedPermissionDenied(w, "")
				return
			}
		}
		if pr.Role == interactionRoleExtension {
			// A pending card the token is never shown (health space, private) is answered as if it did not exist, the
			// same 404 its read routes give, before any answer is forwarded (#12216).
			if _, hidden := d.PendingCardHiddenFromExtensions(r.PathValue("id")); hidden {
				writeErr(w, http.StatusNotFound, interactionUnknownCard)
				return
			}
			if why, mode, mid, sid := d.ExtensionResolveRefused(r, r.PathValue("id"), res); why != "" { // extension_modes.go
				d.RefuseExtensionMode(w, r, mid, sid, mode, why)
				return
			}
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		d.ForwardByInteraction(w, d.CaptureOwnerAnswer(r))
	}))))
	// A clarification is an owner's free-text message to the originating
	// conversation, not a card answer. Restricted answer-only devices and
	// extension principals cannot speak as the owner here. The operation receipt
	// and the manager's client_msg_id together make an unchanged retry one message.
	api.HandleFunc("POST /api/v1/interactions/{id}/clarify", d.WithoutTerminalControls(d.WithNormalizedDisplayMirror(d.WithClientOp("clarify", func(w http.ResponseWriter, r *http.Request) {
		if d.AnswerOnly(r) || d.Principal(r).Role == interactionRoleExtension {
			writeErr(w, http.StatusForbidden, errors.New("only the owner can ask an approval question"))
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<16))
		if err != nil {
			writeBodyErr(w, err, err)
			return
		}
		var in struct {
			Text        string `json:"text"`
			ClientMsgID string `json:"client_msg_id"`
		}
		if json.Unmarshal(body, &in) == nil {
			clientID := strings.TrimSpace(in.ClientMsgID)
			ix, pending := d.PendingInteraction(r.PathValue("id"))
			question := assistantwire.ClarificationProof{InteractionID: r.PathValue("id"), MachineID: ix.MachineID,
				SessionID: ix.SessionID, Text: in.Text, ClientMsgID: clientID}
			if pending && ix.CanClarify && utf8.RuneCountInString(strings.TrimSpace(in.Text)) <= 1000 {
				manager := cmp.Or(ix.Manager, assistantwire.AssistantID)
				r, body = d.CaptureClarificationProof(r, in.Text, question, manager, body)
			}
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		d.ForwardByInteraction(w, r)
	}))))
	// Body client_id uses the same durable operation receipts as resolve.
	api.HandleFunc("POST /api/v1/interactions/{id}/choose", d.WithReplyReceipt("choose", func(w http.ResponseWriter, r *http.Request) {
		interactionChoose(w, r, d)
	}))
	// "Change answer": a question the assistant answered gets the user's answer (assistant/fleet_delegate.go); a device that may
	// only answer cards does not send agents messages.
	api.HandleFunc("POST /api/v1/interactions/{id}/reanswer", d.WithoutTerminalControls(func(w http.ResponseWriter, r *http.Request) {
		if d.AnswerOnly(r) {
			writeErr(w, http.StatusForbidden, errors.New("this device can only answer with a card's own choices"))
			return
		}
		d.ForwardByRequest(w, r) // answered already: no longer pending, the request names its manager
	}))
	// Card view receipt: starts the short countdown on an unseen owner-only timed card (e.g. secret_run / secret_handoff).
	// Restricted devices and extension tokens cannot claim the owner saw the card.
	api.HandleFunc("POST /api/v1/interactions/{id}/seen", d.WithoutTerminalControls(func(w http.ResponseWriter, r *http.Request) {
		if d.AnswerOnly(r) || d.Principal(r).Role != tokenRoleFull {
			writeErr(w, http.StatusForbidden, errors.New("only a full user device can mark a card seen"))
			return
		}
		d.ForwardByInteraction(w, r)
	}))
	api.HandleFunc("GET /api/v1/interactions/history", func(w http.ResponseWriter, r *http.Request) {
		if d.RequestHasElicitation(r) {
			r.Header.Set(assistantwire.ElicitationHeader, "1")
		} else {
			r.Header.Del(assistantwire.ElicitationHeader)
		}
		d.ForwardByRequest(w, r)
	})
	// Manual mark as read (#7356): the hub drops an automatic seen before it reaches the session's owner (read_settings.go)
	api.HandleFunc("POST /api/v1/sessions/{mid}/{sid}/seen", d.PostSeen)
}

// interactionChoose maps a notification's option indexes to full labels and forwards the
// same Resolution.Answers as the app to the card's manager.
func interactionChoose(w http.ResponseWriter, r *http.Request, d InteractionRoutesDeps) {
	refuse := func(status int, code string) {
		writeErrCode(w, status, code, errors.New(i18n.T(d.RequestLang(r), "hub-choose."+code)))
	}
	var in struct {
		Option   *int   `json:"option"`
		Options  []*int `json:"options"`
		Rev      string `json:"rev"`
		ClientID string `json:"client_id"`
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<10))
	if bodyTooLarge(err) {
		refuse(http.StatusRequestEntityTooLarge, proto.CodeTooLarge)
		return
	}
	if err != nil || json.Unmarshal(raw, &in) != nil {
		refuse(http.StatusBadRequest, "bad_request")
		return
	}
	id := r.PathValue("id")
	ix, pending := d.PendingInteraction(id)
	if !pending {
		// The hub retains pending cards only: unknown, answered and withdrawn IDs
		// all mean that a notification can no longer answer this card.
		refuse(http.StatusConflict, ChooseNotPendingCode)
		return
	}
	if d.Principal(r).Role == tokenRoleScoped && !d.ScopedQuestion(ix) {
		d.ScopedPermissionDenied(w, "")
		return
	}
	// A pending card the token may not act on (health space, private) is answered as if it did not exist, the same 404
	// its read routes give, before the option is forwarded (#12216).
	if d.Principal(r).Role == interactionRoleExtension && d.ActionCardHiddenFromExtensions(ix) {
		writeErr(w, http.StatusNotFound, interactionUnknownCard)
		return
	}
	q, ok := d.AskQuestion(ix)
	if !ok || ix.ToolName == proto.SecretHandoffTool { // a hand-off card is approved on the card only (secret_handoff.go)
		refuse(http.StatusBadRequest, "not_choosable")
		return
	}
	picks := in.Options
	if in.Option != nil {
		picks = []*int{in.Option}
	}
	if in.Rev == "" || len(picks) == 0 || in.Option != nil && in.Options != nil {
		refuse(http.StatusBadRequest, "bad_request")
		return
	}
	if in.Rev != d.AskRev(q) {
		refuse(http.StatusConflict, ChooseAskChangedCode)
		return
	}
	if !q.MultiSelect && len(picks) > 1 {
		refuse(http.StatusBadRequest, "single_select")
		return
	}
	chosen := make([]bool, len(q.Options))
	for _, pick := range picks {
		if pick == nil || *pick < 0 || *pick >= len(q.Options) || chosen[*pick] {
			refuse(http.StatusBadRequest, "invalid_choice")
			return
		}
		chosen[*pick] = true
	}
	var labels []string
	for i, option := range q.Options {
		if chosen[i] {
			labels = append(labels, option.Label)
		}
	}
	// Bind to the validated snapshot even if a resolved event removes it now.
	manager, ok := d.Owner(w, r, func(r *http.Request) (string, error) {
		return d.ExtensionsOwn(r, ix.Manager)
	})
	if !ok {
		return
	}
	body, _ := json.Marshal(proto.Resolution{Answers: map[string]string{q.Question: strings.Join(labels, ", ")}})
	fwd := r.Clone(r.Context())
	fwd.URL.Path, fwd.URL.RawPath = "/api/v1/interactions/"+id+"/resolve", ""
	fwd.Body, fwd.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	gotStatus, gotHeader, gotBody := d.ForwardSendRecorded(fwd, manager)
	var result struct {
		Already bool `json:"already"`
	}
	_ = json.Unmarshal(gotBody, &result)
	if gotStatus == http.StatusGone || gotStatus == http.StatusOK && result.Already {
		refuse(http.StatusConflict, ChooseNotPendingCode)
		return
	}
	maps.Copy(w.Header(), gotHeader)
	w.WriteHeader(gotStatus)
	_, _ = w.Write(gotBody)
}
