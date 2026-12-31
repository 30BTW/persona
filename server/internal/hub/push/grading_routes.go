package push

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	pushapp "github.com/nwverse/persona/server/internal/hub/push/app"
	"github.com/nwverse/persona/server/internal/hub/push/rules"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	gradingLayerBodyLimit = 16 << 10
	gradingMaxFieldRunes  = 128
	// GradingLayerBodyLimit is the largest extension-layer or preview request body. The Hub root keeps an alias for
	// its white-box tests.
	GradingLayerBodyLimit = gradingLayerBodyLimit
	// statsDaysMax is the export-free bound used by daily stats validation.
	statsDaysMax = 14
	// CodeLayerTaken reports a different manager/source owns the singleton layer.
	CodeLayerTaken = "layer_taken"
	// CodeLayerOwnershipDenied refuses an extension that names another extension's layer.
	CodeLayerOwnershipDenied = "layer_ownership_denied"
)

// HeldPush is one push the grading filter held back, as the read-only API returns it. It is an alias to an
// unexported wire shape so this package adds no exported-field record.
type HeldPush = heldPush

type heldPush struct {
	At         time.Time `json:"at"`
	Level      string    `json:"level"`
	Reason     string    `json:"reason"`
	Title      string    `json:"title,omitempty"`
	Body       string    `json:"body,omitempty"`
	RelatedKey string    `json:"related_key,omitempty"`
	TodoID     string    `json:"todo_id,omitempty"`
	MachineID  string    `json:"machine_id,omitempty"`
	SessionID  string    `json:"session_id,omitempty"`
	Manager    string    `json:"manager,omitempty"`
	// Also holds the titles of P1 conclusion pushes that merged into this one: several conclusion cards arriving in
	// the same minute become one intercepted entry instead of a stack.
	Also []string `json:"also,omitempty"`
	// InOrca: it is about a card of a bot in a blocked folder, which is asked in Orca alone (LeaveToOrca).
	InOrca bool `json:"in_orca,omitempty"`
}

// Listed is e as somebody who asks gets it: without the words of a card that is asked in Orca alone.
func (e heldPush) Listed() HeldPush {
	if e.Also = slices.Clone(e.Also); e.InOrca {
		e.Title, e.Body, e.Also = "", "", nil
	}
	return e
}

// LeaveToOrca marks in list what was held back about ix when that is told as the card of a bot in a blocked folder (#51007), and takes
// the mark off when the same card is told as another again. The words stay with the record.
func LeaveToOrca(list []HeldPush, ix proto.Interaction) (changed bool) {
	inOrca := ix.Bot != nil && ix.Bot.Blocked
	for i := range list {
		e := &list[i] // an entry may have several cards of one chat in it (Also)
		about := e.RelatedKey == "ix:"+ix.ID || strings.HasPrefix(e.RelatedKey, "ix:") && e.MachineID == ix.MachineID && e.SessionID == ix.SessionID
		if about && e.InOrca != inOrca {
			e.InOrca, changed = inOrca, true
		}
	}
	return changed
}

// CloneHeld is a copy of list to write away.
func CloneHeld(list []HeldPush) []HeldPush {
	out := make([]HeldPush, len(list))
	for i, e := range list {
		e.Also = slices.Clone(e.Also)
		out[i] = e
	}
	return out
}

// DayStats is one UTC calendar day's delivery counts for one manager.
type DayStats = dayStats

type dayStats struct {
	Date        string         `json:"date"`
	Manager     string         `json:"manager"`
	Sent        int            `json:"sent"`
	Intercepted int            `json:"intercepted"`
	ByReason    map[string]int `json:"by_reason,omitempty"`
}

// Layer is the persisted singleton extension layer, shared with the root's grading store adapter.
type Layer = rules.Layer

// layerKey identifies the single push grading layer owned by one extension on one manager.
type layerKey struct {
	Manager   string
	Extension string
}

// Principal is the authenticated identity facts the grading routes need. ExtensionToken and FullCredential are
// mutually exclusive for the roles these routes accept; every other role is refused.
type Principal = principal

type principal struct {
	ExtensionToken bool
	FullCredential bool
	// Extension is the extension id for an extension token, empty otherwise.
	Extension string
	// Manager is the extension token's own manager, and empty for every other credential.
	Manager string
}

// LayerView is the public HTTP representation of the persisted singleton extension layer. Manager stays internal to
// storage and ownership enforcement; Source carries the public extension:<id> attribution.
type LayerView = layerView

type layerView struct {
	Source    string                  `json:"source"`
	UpdatedAt time.Time               `json:"updated_at"`
	Revision  int64                   `json:"revision"`
	Config    pushburst.GradingConfig `json:"config"`
}

// LayerResponse answers layer reads and writes.
type LayerResponse = layerResponse

type layerResponse struct {
	Layer         *LayerView `json:"layer"`
	OwnerEnabled  bool       `json:"owner_enabled"`
	AttentionMode string     `json:"attention_mode"`
}

// LayerDeleteResponse answers layer deletion.
type LayerDeleteResponse = layerDeleteResponse

type layerDeleteResponse struct {
	OK            bool   `json:"ok"`
	Removed       bool   `json:"removed"`
	OwnerEnabled  bool   `json:"owner_enabled"`
	AttentionMode string `json:"attention_mode"`
}

// PreviewNotification is the notification a grading preview evaluates.
type PreviewNotification = previewNotification

type previewNotification struct {
	Kind         string                      `json:"kind,omitempty"`
	Level        string                      `json:"level,omitempty"`
	RelatedKey   string                      `json:"related_key,omitempty"`
	MachineID    string                      `json:"machine_id,omitempty"`
	SessionID    string                      `json:"session_id,omitempty"`
	TodoID       string                      `json:"todo_id,omitempty"`
	Track        string                      `json:"track,omitempty"`
	Depth        string                      `json:"depth,omitempty"`
	Manager      string                      `json:"manager,omitempty"`
	Extension    string                      `json:"extension,omitempty"`
	Asked        *bool                       `json:"asked,omitempty"`
	Done         bool                        `json:"done,omitempty"`
	System       bool                        `json:"system,omitempty"`
	GateClass    assistantwire.PushGateClass `json:"gate_class,omitempty"`
	UnverifiedP0 bool                        `json:"unverified_p0,omitempty"`
	Title        string                      `json:"title,omitempty"`
	Body         string                      `json:"body,omitempty"`
}

type previewRequest struct {
	Notification previewNotification
	Draft        *pushburst.GradingConfig
	DropLayer    bool
}

// PreviewResponse is the read-only grading verdict returned by POST /api/v1/push/grading/preview. Reason carries
// the neutral evaluator outcome ("held", "silenced", "deduped") or an active attention-mode reason ("attn_*");
// LiveReason carries the exact reason live delivery persists on the intercept boundary.
type PreviewResponse = previewResponse

type previewResponse struct {
	Allow              bool              `json:"allow"`
	Held               bool              `json:"held"`
	Action             string            `json:"action"`
	Reason             string            `json:"reason,omitempty"`
	LiveReason         string            `json:"live_reason,omitempty"`
	Hush               bool              `json:"hush"`
	InputLevel         string            `json:"input_level"`
	EffectiveLevel     string            `json:"effective_level"`
	Source             string            `json:"source"`
	OwnerEnabled       bool              `json:"owner_enabled"`
	EffectiveGrading   bool              `json:"effective_grading"`
	AttentionMode      string            `json:"attention_mode"`
	DedupWindowSeconds int               `json:"dedup_window_seconds"`
	DedupHit           bool              `json:"dedup_hit"`
	LayerSource        string            `json:"layer_source,omitempty"`
	By                 map[string]string `json:"by,omitempty"`
}

// PreviewInput is the validated preview request after manager and extension-layer ownership resolution. The Hub
// root translates it into the live delivery policy and evaluates it without writing state.
type PreviewInput = previewInput

type previewInput struct {
	Notification previewNotification
	Manager      string
	Draft        *Layer
	DropLayer    bool
}

// GradingDeps binds the push-grading HTTP API to the Hub root's switch, records, store, ownership and preview
// adapters. Each function is called only after the same authentication and ownership checks as before the routes
// moved here.
type GradingDeps = gradingDeps

type gradingDeps struct {
	Principal              func(*http.Request) Principal
	NamedManager           func(*http.Request) string
	InterceptReaderAllowed func(*http.Request) bool

	GradingEnabled func() bool
	SetGrading     func(context.Context, bool) error
	HeldPushes     func(manager string) []HeldPush
	DailyStats     func(since time.Time, manager string) []DayStats
	StatsNow       func() time.Time
	LayerNow       func() time.Time
	// MaxStatsAge is the oldest record retained by push grading; daily stats never start before it.
	MaxStatsAge time.Duration

	OwnerStatus        func() (ownerEnabled bool, attentionMode string)
	ReadLayer          func(context.Context) (*Layer, error)
	WriteLayer         func(context.Context, Layer) (Layer, error)
	DeleteLayer        func(ctx context.Context, manager, source string, revision int64) (bool, error)
	ClearLayer         func(ctx context.Context, manager, source string) (bool, error)
	InvalidateCache    func()
	AssistantUpdated   func()
	RejectOtherManager func(w http.ResponseWriter)
	OwnsRef            func(manager, machine, session string) bool
	Preview            func(context.Context, PreviewInput) (PreviewResponse, error)
}

// RegisterGradingRoutes mounts the owner switch, held-push list, daily counts, extension layer and preview routes.
// The two legacy ln-mode aliases stay registered in the Hub root because the upgrade-retirement ledger anchors them
// to push_grading.go.
func RegisterGradingRoutes(api *http.ServeMux, d GradingDeps) {
	api.HandleFunc("GET /api/v1/push/grading", func(w http.ResponseWriter, r *http.Request) {
		GetGrading(w, r, d)
	})
	api.HandleFunc("PUT /api/v1/push/grading", func(w http.ResponseWriter, r *http.Request) {
		PutGrading(w, r, d)
	})
	api.HandleFunc("GET /api/v1/push/intercepts", func(w http.ResponseWriter, r *http.Request) {
		p := d.Principal(r)
		if p.ExtensionToken && !d.InterceptReaderAllowed(r) {
			// The notify scope alone is not enough: held pushes can carry the owner's content, so only extension IDs
			// the hub configuration explicitly lists may read them.
			writeErr(w, http.StatusForbidden, errors.New("this extension is not allowed to read held pushes"))
			return
		}
		// The manager filter runs before the 200-entry limit: an extension token reads only its own manager's held
		// pushes; a full credential reads every manager's. Bodies are summaries already.
		view := d.HeldPushes(p.Manager)
		apierr.WriteJSON(w, struct {
			Intercepts []HeldPush `json:"intercepts"`
		}{Intercepts: view})
	})
	api.HandleFunc("GET /api/v1/push/stats/daily", func(w http.ResponseWriter, r *http.Request) {
		now := d.StatsNow().UTC()
		since := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
		q := r.URL.Query()
		if raw := q.Get("since"); raw != "" {
			parsed, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				writeErr(w, http.StatusBadRequest, errors.New("since must be an RFC3339 timestamp"))
				return
			}
			since = parsed
		} else if raw := q.Get("days"); raw != "" {
			days, err := strconv.Atoi(raw)
			if err != nil || days < 1 || days > statsDaysMax {
				writeErr(w, http.StatusBadRequest, fmt.Errorf("days must be a number from 1 to %d", statsDaysMax))
				return
			}
			since = since.AddDate(0, 0, -(days - 1))
		}
		if oldest := now.Add(-d.MaxStatsAge); since.Before(oldest) {
			since = oldest
		}
		p := d.Principal(r)
		// Field order matches the former map body's JSON key order: days, since.
		apierr.WriteJSON(w, struct {
			Days  []DayStats `json:"days"`
			Since string     `json:"since"`
		}{Days: d.DailyStats(since, p.Manager), Since: since.UTC().Format(time.RFC3339)})
	})
	registerLayerRoutes(api, d)
}

// GetGrading serves GET /api/v1/push/grading and the root's legacy ln-mode alias.
func GetGrading(w http.ResponseWriter, _ *http.Request, d GradingDeps) {
	apierr.WriteJSON(w, struct {
		Enabled bool `json:"enabled"`
	}{Enabled: d.GradingEnabled()})
}

// PutGrading serves PUT /api/v1/push/grading and the root's legacy ln-mode alias.
func PutGrading(w http.ResponseWriter, r *http.Request, d GradingDeps) {
	if d.Principal(r).ExtensionToken {
		writeErr(w, http.StatusForbidden, errors.New("the ln mode switch is for the hub's own apps"))
		return
	}
	var body struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeJSONBody(w, r, &body, 1<<10); err != nil {
		writeBodyErr(w, err)
		return
	}
	if err := d.SetGrading(r.Context(), body.Enabled); err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	apierr.WriteJSON(w, struct {
		Enabled bool `json:"enabled"`
	}{Enabled: body.Enabled})
}

func registerLayerRoutes(api *http.ServeMux, d GradingDeps) {
	h := &layerRoutes{d: d}
	api.HandleFunc("GET /api/v1/push/grading/layer", h.get)
	api.HandleFunc("PUT /api/v1/push/grading/layer", h.put)
	api.HandleFunc("DELETE /api/v1/push/grading/layer", h.delete)
	api.HandleFunc("POST /api/v1/push/grading/preview", h.preview)
}

type layerRoutes struct {
	d GradingDeps
}

func (h *layerRoutes) checkOwnership(w http.ResponseWriter, r *http.Request, bodyExt, bodyMgr string) (layerKey, bool) {
	p := h.d.Principal(r)
	if p.Extension == "" {
		writeErrCode(w, http.StatusForbidden, CodeLayerOwnershipDenied, errors.New("extension identity is required"))
		return layerKey{}, false
	}
	ownMgr := rules.NormalizeManager(p.Manager)
	q := r.URL.Query()
	hdrMgr := strings.TrimSpace(r.Header.Get(assistantwire.ManagerHeader))
	qMgr := strings.TrimSpace(q.Get(assistantwire.ManagerQuery))
	bMgr := strings.TrimSpace(bodyMgr)
	if (hdrMgr != "" && hdrMgr != ownMgr) || (qMgr != "" && qMgr != ownMgr) || (bMgr != "" && bMgr != ownMgr) {
		h.d.RejectOtherManager(w)
		return layerKey{}, false
	}
	qExt := strings.TrimSpace(q.Get("extension"))
	if qExt != "" && qExt != p.Extension {
		writeErrCode(w, http.StatusForbidden, CodeLayerOwnershipDenied, errors.New("an extension may access only its own push grading layer"))
		return layerKey{}, false
	}
	if bExt := strings.TrimSpace(bodyExt); bExt != "" && bExt != p.Extension {
		writeErrCode(w, http.StatusForbidden, CodeLayerOwnershipDenied, errors.New("an extension may modify only its own push grading layer"))
		return layerKey{}, false
	}
	return layerKey{Manager: ownMgr, Extension: p.Extension}, true
}

func layerViewOf(layer *Layer) *LayerView {
	if layer == nil {
		return nil
	}
	return &LayerView{
		Source:    layer.Source,
		UpdatedAt: layer.UpdatedAt,
		Revision:  layer.Revision,
		Config:    layer.Config,
	}
}

func (h *layerRoutes) get(w http.ResponseWriter, r *http.Request) {
	d := h.d
	p := d.Principal(r)
	if !p.ExtensionToken && !p.FullCredential {
		writeErr(w, http.StatusForbidden, errors.New("this credential cannot read push grading layers"))
		return
	}
	var extKey layerKey
	if p.ExtensionToken {
		var ok bool
		extKey, ok = h.checkOwnership(w, r, "", "")
		if !ok {
			return
		}
	}
	layer, err := d.ReadLayer(r.Context())
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	var view *LayerView
	if layer != nil {
		layerMgr := rules.NormalizeManager(layer.Manager)
		if p.ExtensionToken {
			if layerMgr == extKey.Manager && layer.Source == pushapp.ExtensionSource(extKey.Extension) {
				view = layerViewOf(layer)
			}
		} else {
			qMgr := strings.TrimSpace(d.NamedManager(r))
			qExt := strings.TrimSpace(r.URL.Query().Get("extension"))
			mgrOK := qMgr == "" || layerMgr == rules.NormalizeManager(qMgr)
			extOK := qExt == "" || layer.Source == pushapp.ExtensionSource(qExt)
			if mgrOK && extOK {
				view = layerViewOf(layer)
			}
		}
	}
	ownerEnabled, attentionMode := d.OwnerStatus()
	apierr.WriteJSON(w, LayerResponse{Layer: view, OwnerEnabled: ownerEnabled, AttentionMode: attentionMode})
}

func (h *layerRoutes) put(w http.ResponseWriter, r *http.Request) {
	d := h.d
	p := d.Principal(r)
	if !p.ExtensionToken {
		writeErr(w, http.StatusForbidden, errors.New("push grading layers belong to extensions; use PUT /api/v1/push/grading for owner settings"))
		return
	}
	key, ok := h.checkOwnership(w, r, "", "")
	if !ok {
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, gradingLayerBodyLimit))
	if err != nil {
		writeBodyErr(w, err)
		return
	}
	if err := CheckUniqueObjectKeys(raw); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	cfg, err := pushburst.ParseConfig(raw)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := cfg.Validate(true); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	layer := Layer{
		Source:    pushapp.ExtensionSource(key.Extension),
		Manager:   key.Manager,
		UpdatedAt: d.LayerNow().UTC(),
		Config:    cfg,
	}
	saved, err := d.WriteLayer(r.Context(), layer)
	if errors.Is(err, pushapp.ErrLayerTaken) {
		writeErrCode(w, http.StatusConflict, CodeLayerTaken, errors.New("push grading layer is already owned by another extension"))
		return
	}
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	d.InvalidateCache()
	d.AssistantUpdated()
	ownerEnabled, attentionMode := d.OwnerStatus()
	apierr.WriteJSON(w, LayerResponse{Layer: layerViewOf(&saved), OwnerEnabled: ownerEnabled, AttentionMode: attentionMode})
}

func (h *layerRoutes) delete(w http.ResponseWriter, r *http.Request) {
	d := h.d
	p := d.Principal(r)
	if !p.ExtensionToken && !p.FullCredential {
		writeErr(w, http.StatusForbidden, errors.New("this credential cannot remove push grading layers"))
		return
	}
	if p.ExtensionToken {
		key, ok := h.checkOwnership(w, r, "", "")
		if !ok {
			return
		}
		var revision int64
		if rawRev := strings.TrimSpace(r.URL.Query().Get("revision")); rawRev != "" {
			parsed, err := strconv.ParseInt(rawRev, 10, 64)
			if err != nil || parsed < 1 {
				writeErr(w, http.StatusBadRequest, errors.New("revision must be a positive integer"))
				return
			}
			revision = parsed
		}
		removed, err := d.DeleteLayer(r.Context(), key.Manager, pushapp.ExtensionSource(key.Extension), revision)
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, err)
			return
		}
		if removed {
			d.InvalidateCache()
			d.AssistantUpdated()
		}
		ownerEnabled, attentionMode := d.OwnerStatus()
		apierr.WriteJSON(w, LayerDeleteResponse{OK: true, Removed: removed, OwnerEnabled: ownerEnabled, AttentionMode: attentionMode})
		return
	}
	qMgr := strings.TrimSpace(d.NamedManager(r))
	if qMgr != "" {
		qMgr = rules.NormalizeManager(qMgr)
	}
	source := pushapp.ExtensionSource(r.URL.Query().Get("extension"))
	removed, err := d.ClearLayer(r.Context(), qMgr, source)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	if removed {
		d.InvalidateCache()
		d.AssistantUpdated()
	}
	ownerEnabled, attentionMode := d.OwnerStatus()
	apierr.WriteJSON(w, LayerDeleteResponse{OK: true, Removed: removed, OwnerEnabled: ownerEnabled, AttentionMode: attentionMode})
}

func (h *layerRoutes) preview(w http.ResponseWriter, r *http.Request) {
	d := h.d
	p := d.Principal(r)
	if !p.ExtensionToken && !p.FullCredential {
		writeErr(w, http.StatusForbidden, errors.New("this credential cannot preview push grading"))
		return
	}
	var extKey layerKey
	if p.ExtensionToken {
		var ok bool
		extKey, ok = h.checkOwnership(w, r, "", "")
		if !ok {
			return
		}
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, gradingLayerBodyLimit))
	if err != nil {
		writeBodyErr(w, err)
		return
	}
	req, err := decodePreviewRequest(raw)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	var draft *Layer
	mgr := rules.NormalizeManager(cmp.Or(req.Notification.Manager, d.NamedManager(r)))
	if p.ExtensionToken {
		if req.Notification.Manager != "" && rules.NormalizeManager(req.Notification.Manager) != extKey.Manager {
			d.RejectOtherManager(w)
			return
		}
		if !d.OwnsRef(extKey.Manager, req.Notification.MachineID, req.Notification.SessionID) {
			d.RejectOtherManager(w)
			return
		}
		mgr = extKey.Manager
		if req.Draft != nil {
			draft = &Layer{
				Source:  pushapp.ExtensionSource(extKey.Extension),
				Manager: extKey.Manager,
				Config:  *req.Draft,
			}
		}
	} else if req.Draft != nil {
		draft = &Layer{Source: "draft", Manager: mgr, Config: *req.Draft}
	}
	decision, err := d.Preview(r.Context(), PreviewInput{
		Notification: req.Notification,
		Manager:      mgr,
		Draft:        draft,
		DropLayer:    req.DropLayer,
	})
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	apierr.WriteJSON(w, decision)
}

func validGradingKind(kind string) bool {
	switch kind {
	case assistantwire.NotifyInput, assistantwire.NotifyPush, assistantwire.NotifyDone,
		assistantwire.NotifyReply, assistantwire.NotifyDecide, "alert":
		return true
	default:
		return false
	}
}

func validGradingLevel(level string) bool {
	switch level {
	case assistantwire.LevelP0, assistantwire.LevelP1, assistantwire.LevelP2:
		return true
	default:
		return false
	}
}

func validGradingDepth(depth string) bool {
	return depth == "" || depth == assistantwire.DepthQuick || depth == assistantwire.DepthDeep
}

func validGradingField(s string, maxRunes int) bool {
	if s == "" {
		return true
	}
	if strings.TrimSpace(s) != s || utf8.RuneCountInString(s) > maxRunes {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

func (n previewNotification) validate() error {
	if n.Kind != "" && !validGradingKind(n.Kind) {
		return errors.New("notification.kind must be input, assistant, done, reply, decide or alert")
	}
	if n.Level != "" && !validGradingLevel(n.Level) {
		return errors.New("notification.level must be P0, P1 or P2")
	}
	if !validGradingDepth(n.Depth) {
		return errors.New("notification.depth must be quick or deep")
	}
	if n.GateClass != "" && !n.GateClass.Valid() {
		return errors.New("notification.gate_class must be decision, subscribed, urgent or silent")
	}
	for name, val := range map[string]string{
		"related_key": n.RelatedKey,
		"machine_id":  n.MachineID,
		"session_id":  n.SessionID,
		"todo_id":     n.TodoID,
		"track":       n.Track,
		"manager":     n.Manager,
		"extension":   n.Extension,
	} {
		if !validGradingField(val, gradingMaxFieldRunes) {
			return fmt.Errorf("notification.%s is invalid", name)
		}
	}
	if utf8.RuneCountInString(n.Title) > extwire.NotifyTitleMost {
		return errors.New("notification.title is too long")
	}
	if utf8.RuneCountInString(n.Body) > extwire.NotifyBodyMost {
		return errors.New("notification.body is too long")
	}
	return nil
}

func decodePreviewRequest(raw []byte) (previewRequest, error) {
	if err := CheckUniqueObjectKeys(raw); err != nil {
		return previewRequest{}, err
	}
	obj, err := pushburst.DecodeGradingObject(raw, "notification", "layer")
	if err != nil {
		return previewRequest{}, err
	}
	rawNotif, ok := obj["notification"]
	if !ok || pushburst.GradingNull(rawNotif) {
		return previewRequest{}, errors.New("notification is required")
	}
	var req previewRequest
	dec := json.NewDecoder(bytes.NewReader(rawNotif))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req.Notification); err != nil {
		return previewRequest{}, err
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return previewRequest{}, errors.New("notification must be a single JSON object")
	}
	if err := req.Notification.validate(); err != nil {
		return previewRequest{}, err
	}
	if rawLayer, hasLayer := obj["layer"]; hasLayer {
		if pushburst.GradingNull(rawLayer) {
			req.DropLayer = true
		} else {
			cfg, err := pushburst.ParseConfig(rawLayer)
			if err != nil {
				return previewRequest{}, err
			}
			if err := cfg.Validate(true); err != nil {
				return previewRequest{}, err
			}
			req.Draft = &cfg
		}
	}
	return req, nil
}

// CheckUniqueObjectKeys verifies that raw is a single JSON object with no duplicate or case-colliding keys at any
// depth. The Hub root also uses it for update-policy requests.
func CheckUniqueObjectKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	type frame struct {
		object, wantKey bool
		keys            map[string]bool
	}
	var stack []*frame
	valueDone := func() {
		if n := len(stack); n > 0 && stack[n-1].object {
			stack[n-1].wantKey = true
		}
	}
	values := 0
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if len(stack) == 0 {
			if values++; values > 1 {
				return errors.New("request body must contain a single JSON object")
			}
			if d, ok := tok.(json.Delim); !ok || d != '{' {
				return errors.New("request body must be a JSON object")
			}
		}
		if n := len(stack); n > 0 && stack[n-1].object && stack[n-1].wantKey {
			if d, ok := tok.(json.Delim); ok && d == '}' {
				stack = stack[:n-1]
				valueDone()
				continue
			}
			k, _ := tok.(string)
			folded := foldObjectKey(k)
			if stack[n-1].keys[folded] {
				return fmt.Errorf("duplicate key %q", textfmt.Clip(k, 64))
			}
			stack[n-1].keys[folded] = true
			stack[n-1].wantKey = false
			continue
		}
		switch tok {
		case json.Delim('{'):
			stack = append(stack, &frame{object: true, wantKey: true, keys: map[string]bool{}})
		case json.Delim('['):
			stack = append(stack, &frame{})
		case json.Delim(']'):
			stack = stack[:len(stack)-1]
			valueDone()
		default:
			valueDone()
		}
	}
	if values == 0 || len(stack) > 0 {
		return errors.New("request body must be a JSON object")
	}
	return nil
}

// foldObjectKey maps s to its canonical Unicode simple-case-folding key so two
// keys produce the same map key if and only if strings.EqualFold(a, b) is true
// (matching Go's encoding/json struct-field matching).
func foldObjectKey(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		b.WriteRune(canonicalFoldRune(r))
	}
	return b.String()
}

func canonicalFoldRune(r rune) rune {
	if r < utf8.RuneSelf {
		if 'A' <= r && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}
	minR := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		if f < minR {
			minR = f
		}
	}
	if 'A' <= minR && minR <= 'Z' {
		return minR + ('a' - 'A')
	}
	return minR
}
