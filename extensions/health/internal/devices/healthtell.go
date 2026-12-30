package devices

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/healthapi"
)

// TellState is the independently observable lifecycle of a told entry.
// Received means persisted; delivered means the trusted host accepted it into
// the normal conversation pipeline; executed means that pipeline reported the
// turn actually ran. A delivery acknowledgement never implies execution.
type TellState string

const (
	TellReceived  TellState = "received"
	TellDelivered TellState = "delivered"
	TellExecuted  TellState = "executed"
	// TellFailed is a terminal legacy failure. It never becomes received
	// again and the delivery worker skips it.
	TellFailed TellState = "failed"
)

// Valid reports whether s is one of the lifecycle states.
func (s TellState) Valid() bool {
	switch s {
	case TellReceived, TellDelivered, TellExecuted, TellFailed:
		return true
	default:
		return false
	}
}

// TellRequest is the owner's sentence from a shortcut, watch action or typed
// tool. It intentionally has no conversation, machine, space, source or
// approval fields: those come only from VerifiedCaller.
type TellRequest struct {
	ClientID string `json:"client_id"`
	Text     string `json:"text"`
}

// ParseTellRequest decodes a device upload and rejects self-reported routing
// or source fields instead of ignoring them.
func ParseTellRequest(body []byte) (TellRequest, error) {
	var req TellRequest
	if err := decodeStrictJSON(body, &req); err != nil {
		return TellRequest{}, ErrInvalidQuery
	}
	req.ClientID = strings.TrimSpace(req.ClientID)
	if !validClientID(req.ClientID) {
		return TellRequest{}, ErrInvalidQuery
	}
	text, err := cleanTellText(req.Text)
	if err != nil {
		return TellRequest{}, err
	}
	req.Text = text
	return req, nil
}

// ReceiveTellCommand is the explicit domain mapping produced from a verified
// request. Space and Installation come from the caller binding; Source comes
// from the authenticated channel. There is deliberately no session field.
type ReceiveTellCommand struct {
	InstallationID string
	SpaceID        string
	ClientID       string
	Text           string
	Source         CallerSource
	IdempotencyKey string
	ReceivedAt     time.Time
}

// MapTellRequest validates a request and maps it to the domain command. The
// caller must already be verified; service methods also check the bound space.
func MapTellRequest(caller VerifiedCaller, req TellRequest, now time.Time) (ReceiveTellCommand, error) {
	if !caller.valid {
		return ReceiveTellCommand{}, ErrUnverifiedCaller
	}
	clientID := strings.TrimSpace(req.ClientID)
	if !validClientID(clientID) {
		return ReceiveTellCommand{}, ErrInvalidQuery
	}
	text, err := cleanTellText(req.Text)
	if err != nil {
		return ReceiveTellCommand{}, err
	}
	key := tellIdempotencyKey(caller.installationID, clientID)
	return ReceiveTellCommand{
		InstallationID: caller.installationID,
		SpaceID:        caller.spaceID,
		ClientID:       clientID,
		Text:           text,
		Source:         caller.source,
		IdempotencyKey: key,
		ReceivedAt:     now.UTC(),
	}, nil
}

func validClientID(id string) bool {
	if len(id) < 8 || len(id) > 128 {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.', r == '_', r == '-', r == ':':
		default:
			return false
		}
	}
	return true
}

func tellIdempotencyKey(installationID, clientID string) string {
	sum := sha256.Sum256([]byte(installationID + "\x00" + clientID))
	return "tell_" + hex.EncodeToString(sum[:16])
}

// Tell is one persisted inbox entry. Session and machine identifiers are not
// part of this record: the trusted host owns destination selection.
type Tell struct {
	ID             string       `json:"id"`
	InstallationID string       `json:"-"`
	ClientID       string       `json:"-"`
	DeviceID       string       `json:"-"`
	Text           string       `json:"text,omitempty"`
	Source         CallerSource `json:"source"`
	State          TellState    `json:"state"`
	ReceivedAt     time.Time    `json:"received_at"`
	DeliveredAt    time.Time    `json:"delivered_at,omitempty"`
	ExecutedAt     time.Time    `json:"executed_at,omitempty"`
	Attempts       int          `json:"attempts"`
	LastAttemptAt  time.Time    `json:"last_attempt_at,omitempty,omitzero"`
	LastFailure    string       `json:"last_failure,omitempty"`
	DeliveryID     string       `json:"-"`
	ExecutionID    string       `json:"-"`
	// ReconcileRequired is set before each send and stays until its outcome is
	// known: the row is then only looked up, never sent again. An imported row
	// has it when the old Manager could not tell whether it went out.
	ReconcileRequired bool `json:"reconcile_required,omitempty"`
	// HostReceipt says the Manager keeps a receipt for every send of this row.
	// A received row without it is left over from before that, when a claimed
	// Manager refused every delivery: the worker never sends it by itself.
	HostReceipt bool `json:"-"`
}

// reserve marks t in doubt before a send. The host keeps a receipt from here on.
func (t *Tell) reserve() bool {
	if t.State != TellReceived || t.ReconcileRequired {
		return false
	}
	t.ReconcileRequired, t.HostReceipt = true, true
	return true
}

// release frees t for another send, once the host proved that nothing went out.
func (t *Tell) release() bool {
	if t.State != TellReceived || !t.ReconcileRequired {
		return false
	}
	t.ReconcileRequired = false
	return true
}

// TellReceipt is the idempotent answer to receiving a sentence.
type TellReceipt struct {
	Tell      Tell `json:"tell"`
	Duplicate bool `json:"duplicate"`
}

// TellCounts are aggregate state counts for the home status and page overview.
type TellCounts struct {
	Received  int `json:"received"`
	Delivered int `json:"delivered"`
	Executed  int `json:"executed"`
	Failed    int `json:"failed,omitempty"`
}

// Total returns all retained entries.
func (c TellCounts) Total() int { return c.Received + c.Delivered + c.Executed + c.Failed }

// TellQuery pages the inbox.
type TellQuery struct {
	Limit  int    `json:"limit,omitempty"`
	Cursor string `json:"cursor,omitempty"`
}

// TellPage is one bounded inbox page.
type TellPage struct {
	Items      []Tell `json:"items"`
	NextCursor string `json:"next_cursor,omitempty"`
	HasMore    bool   `json:"has_more"`
}

// TellStore is the persistence port. CreateTell is idempotent on
// (installation, client ID). The Mark methods enforce forward-only lifecycle
// transitions. They report whether this call committed the transition.
type TellStore interface {
	CreateTell(ctx context.Context, tell Tell) (Tell, bool, error)
	GetTell(ctx context.Context, id string) (Tell, bool, error)
	GetTellByClient(ctx context.Context, installationID, clientID string) (Tell, bool, error)
	ListTells(ctx context.Context, q TellQuery) (TellPage, error)
	TellCounts(ctx context.Context) (TellCounts, error)
	MarkTellDelivered(ctx context.Context, id, deliveryID string, at time.Time) (Tell, bool, error)
	MarkTellExecuted(ctx context.Context, id, executionID string, at time.Time) (Tell, bool, error)
	RecordTellAttempt(ctx context.Context, id, failure string, at time.Time) (Tell, error)
	// ReserveTellDelivery sets ReconcileRequired before a send; false when the
	// row is not free to be sent. ReleaseTellDelivery clears it, only on proof
	// that nothing went out.
	ReserveTellDelivery(ctx context.Context, id string) (Tell, bool, error)
	ReleaseTellDelivery(ctx context.Context, id string) (Tell, error)
}

// TellDeliveryCommand is sent to the trusted host pipeline. It carries the
// verified installation/space binding and an idempotency key, but no session,
// machine, scheduler task or approval bypass.
type TellDeliveryCommand struct {
	TellID         string
	InstallationID string
	SpaceID        string
	Text           string
	Source         CallerSource
	IdempotencyKey string
	ReceivedAt     time.Time
	UserTimezone   string
}

// TellDeliveryResult is one send attempt answer. Unknown means the transport
// may have delivered it but the acknowledgement was lost.
type TellDeliveryResult struct {
	DeliveryID string
	Accepted   bool
	Unknown    bool
}

// TellDeliveryReceipt is the host's kept answer for one key. A receipt that is
// not Accepted is a send still in doubt; no receipt at all means that nothing
// has gone out under the key so far.
type TellDeliveryReceipt struct {
	Key         string
	DeliveryID  string
	Accepted    bool
	DeliveredAt time.Time
}

// TellDelivery is the host-controlled conversation port. Implementations must
// deduplicate IdempotencyKey and must not expose arbitrary session selection.
type TellDelivery interface {
	DeliverTell(ctx context.Context, cmd TellDeliveryCommand) (TellDeliveryResult, error)
	TellDeliveryReceipt(ctx context.Context, key string) (TellDeliveryReceipt, bool, error)
}

// HealthTell owns receive, delivery and execution transitions.
type HealthTell struct {
	store    TellStore
	delivery TellDelivery
	clock    healthapi.Clock
	spaceID  string
	userZone string
	changed  func()

	installationMu      sync.RWMutex
	installationID      string
	quickInstallationID string
}

const (
	tellRetryInterval = 30 * time.Second
	tellPendingTTL    = 24 * time.Hour
	tellMaxAttempts   = 5

	tellFailureExpired  = "expired"
	tellFailureAttempts = "attempts_exhausted"
	tellFailureUnknown  = "delivery_unknown"
)

// tellDeliveryMu is process-wide so the background worker and a manual page
// retry cannot send the same row concurrently, even across HealthTell values.
var tellDeliveryMu sync.Mutex

// tellFailureStore is optional to keep the base TellStore port small for host
// fakes and alternate stores. RecordStore and MemoryStore implement it.
type tellFailureStore interface {
	MarkTellFailed(ctx context.Context, id, reason string, at time.Time) (Tell, error)
}

// NewHealthTell constructs the inbox. A nil store fails closed on every write;
// a nil delivery leaves entries received until the integration supplies one.
// The optional user timezone is copied into trusted delivery commands.
func NewHealthTell(store TellStore, delivery TellDelivery, clock healthapi.Clock, userTimezone ...string) *HealthTell {
	if clock == nil {
		clock = healthapi.SystemClock{}
	}
	userZone := ""
	if len(userTimezone) > 0 {
		userZone = strings.TrimSpace(userTimezone[0])
	}
	return &HealthTell{
		store: store, delivery: delivery, clock: clock, spaceID: HealthSpaceID, userZone: userZone,
	}
}

func (h *HealthTell) bind(spaceID, installationID string) {
	if spaceID != "" {
		h.spaceID = spaceID
	}
	h.installationMu.Lock()
	h.installationID = installationID
	h.installationMu.Unlock()
}

// BindQuickInstallation pins the Manager-authenticated installation generation used by quick actions. The stable
// record pseudonym from initialization is a different identity, so it remains the pin for ordinary callers while
// the first trusted quick generation is bound separately. A later generation in the same running namespace is
// rejected instead of silently moving the inbox to another installation's idempotency namespace.
func (h *HealthTell) BindQuickInstallation(installation string) error {
	installation = strings.TrimSpace(installation)
	if !validRoutingValue(installation, 128) {
		return ErrUnverifiedCaller
	}
	h.installationMu.Lock()
	defer h.installationMu.Unlock()
	if h.quickInstallationID == "" {
		h.quickInstallationID = installation
		return nil
	}
	if h.quickInstallationID != installation {
		return ErrSpaceMismatch
	}
	return nil
}

func (h *HealthTell) checkCaller(caller VerifiedCaller) error {
	h.installationMu.RLock()
	installationID := h.installationID
	if caller.quick {
		installationID = h.quickInstallationID
	}
	h.installationMu.RUnlock()
	return caller.check(h.spaceID, installationID)
}

func (h *HealthTell) now() time.Time { return h.clock.Now().UTC() }

// Receive validates the verified caller, maps the request and persists it.
// Repeating the same client ID returns the original entry and Duplicate=true.
func (h *HealthTell) Receive(ctx context.Context, caller VerifiedCaller, req TellRequest) (TellReceipt, error) {
	return h.receive(ctx, caller, "", req)
}

// ReceiveCompatManager accepts a request already authenticated by the trusted
// Manager. The caller identity is constructed inside this package; no role,
// installation or scope header from the HTTP request can influence it.
func (h *HealthTell) ReceiveCompatManager(ctx context.Context, req TellRequest) (TellReceipt, error) {
	h.installationMu.RLock()
	installationID := h.installationID
	h.installationMu.RUnlock()
	if installationID == "" {
		installationID = "health-manager"
	}
	caller := VerifiedCaller{
		installationID: installationID,
		spaceID:        h.spaceID,
		source:         SourceShortcut,
		valid:          true,
	}
	receipt, err := h.receive(ctx, caller, "", req)
	if !errors.Is(err, ErrConflict) {
		return receipt, err
	}
	// The legacy Shortcut contract is first-write-wins: retries return the
	// original receipt even when the resent text differs. Other authenticated
	// device surfaces keep their payload-conflict behavior.
	existing, found, lookupErr := h.store.GetTellByClient(ctx, installationID, req.ClientID)
	if lookupErr != nil {
		return TellReceipt{}, lookupErr
	}
	if !found {
		return TellReceipt{}, err
	}
	return TellReceipt{Tell: existing, Duplicate: true}, nil
}

// ReceiveQuick is Receive with the authenticated device identity that owns the quick-operation receipt.
func (h *HealthTell) ReceiveQuick(ctx context.Context, caller VerifiedCaller, deviceID string, req TellRequest) (TellReceipt, error) {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" || len(deviceID) > 128 {
		return TellReceipt{}, ErrUnverifiedCaller
	}
	return h.receive(ctx, caller, deviceID, req)
}

func (h *HealthTell) receive(ctx context.Context, caller VerifiedCaller, deviceID string, req TellRequest) (TellReceipt, error) {
	if err := h.checkCaller(caller); err != nil {
		return TellReceipt{}, err
	}
	cmd, err := MapTellRequest(caller, req, h.now())
	if err != nil {
		return TellReceipt{}, err
	}
	if h.store == nil {
		return TellReceipt{}, ErrUnavailable
	}
	tell := Tell{
		ID:             newID("tell"),
		InstallationID: cmd.InstallationID,
		ClientID:       cmd.ClientID,
		DeviceID:       deviceID,
		Text:           cmd.Text,
		Source:         cmd.Source,
		State:          TellReceived,
		ReceivedAt:     cmd.ReceivedAt,
		HostReceipt:    true,
	}
	stored, created, err := h.store.CreateTell(ctx, tell)
	if err != nil {
		return TellReceipt{}, err
	}
	if created && h.changed != nil {
		h.changed()
	}
	return TellReceipt{Tell: stored, Duplicate: !created}, nil
}

// QuickReceipt returns the tell behind a quick operation id. Only the device that submitted a quick tell may read
// it through this surface; the ordinary owner inbox remains unchanged.
func (h *HealthTell) QuickReceipt(ctx context.Context, caller VerifiedCaller, deviceID, clientID string) (Tell, error) {
	if err := h.checkCaller(caller); err != nil {
		return Tell{}, err
	}
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" || len(deviceID) > 128 {
		return Tell{}, ErrUnverifiedCaller
	}
	if h.store == nil {
		return Tell{}, ErrUnavailable
	}
	if !validClientID(clientID) {
		return Tell{}, ErrInvalidQuery
	}
	tell, ok, err := h.store.GetTellByClient(ctx, caller.installationID, clientID)
	if err != nil {
		return Tell{}, err
	}
	if !ok {
		return Tell{}, ErrNotFound
	}
	if tell.DeviceID == "" || tell.DeviceID != deviceID {
		return Tell{}, ErrUnverifiedCaller
	}
	return tell, nil
}

// Get returns one entry for the authenticated page/detail view.
func (h *HealthTell) Get(ctx context.Context, id string) (Tell, bool, error) {
	if h.store == nil {
		return Tell{}, false, ErrUnavailable
	}
	if !validRoutingValue(id, 128) {
		return Tell{}, false, ErrInvalidQuery
	}
	return h.store.GetTell(ctx, id)
}

// List returns a bounded inbox page.
func (h *HealthTell) List(ctx context.Context, q TellQuery) (TellPage, error) {
	if h.store == nil {
		return TellPage{}, ErrUnavailable
	}
	q.Limit = clampPageSize(q.Limit)
	if q.Cursor != "" && len(q.Cursor) > 1024 {
		return TellPage{}, ErrInvalidQuery
	}
	return h.store.ListTells(ctx, q)
}

// Counts returns aggregate state counts.
func (h *HealthTell) Counts(ctx context.Context) (TellCounts, error) {
	if h.store == nil {
		return TellCounts{}, ErrUnavailable
	}
	return h.store.TellCounts(ctx)
}

// MarkExecuted records the host's execution fact. Skipping the delivered state
// is rejected; a repeated execution callback is idempotent. The caller is the
// verified host/space binding, not a session supplied in request arguments.
func (h *HealthTell) MarkExecuted(ctx context.Context, caller VerifiedCaller, id, executionID string) (Tell, error) {
	if err := h.checkCaller(caller); err != nil {
		return Tell{}, err
	}
	if h.store == nil {
		return Tell{}, ErrUnavailable
	}
	if !validRoutingValue(id, 128) || !validRoutingValue(executionID, 128) {
		return Tell{}, ErrInvalidQuery
	}
	tell, changed, err := h.store.MarkTellExecuted(ctx, id, executionID, h.now())
	if err == nil && changed && h.changed != nil {
		h.changed()
	}
	return tell, err
}

// DeliverOne attempts one received entry now, a left-over one too: the owner
// asked for it on the page. A row of this version whose last attempt was less
// than 30 seconds ago is left untouched.
func (h *HealthTell) DeliverOne(ctx context.Context, id string) (Tell, error) {
	tell, _, err := h.deliverOne(ctx, id, true)
	return tell, err
}

// deliverOne reports whether the host was asked. The process-wide lock covers
// the fresh Get, send and state transition so two callers cannot both act on
// the same received snapshot. A row whose send is in doubt is looked up, and
// goes out again only when the host has no receipt for it.
func (h *HealthTell) deliverOne(ctx context.Context, id string, byOwner bool) (Tell, bool, error) {
	if h.store == nil || h.delivery == nil {
		return Tell{}, false, ErrUnavailable
	}
	tellDeliveryMu.Lock()
	defer tellDeliveryMu.Unlock()

	tell, ok, err := h.store.GetTell(ctx, id)
	if err != nil {
		return Tell{}, false, err
	}
	if !ok {
		return Tell{}, false, ErrNotFound
	}
	// An imported doubt has no host receipt to look up, so it never goes out.
	if tell.State != TellReceived || tell.ReconcileRequired && !tell.HostReceipt {
		return tell, false, nil
	}
	now := h.now()
	expired := !tell.ReceivedAt.IsZero() && now.Sub(tell.ReceivedAt) >= tellPendingTTL
	paced := tell.HostReceipt || !byOwner // an earlier version's try holds the owner up no longer
	if paced && !expired && !tell.LastAttemptAt.IsZero() && now.Sub(tell.LastAttemptAt) < tellRetryInterval {
		return tell, false, nil
	}
	if tell.ReconcileRequired {
		if tell, err = h.reconcile(ctx, tell, expired); err != nil || tell.State != TellReceived {
			return tell, true, err
		}
	}
	switch {
	case expired:
		tell, err = h.fail(ctx, tell, tellFailureExpired)
		return tell, false, err
	case tell.Attempts >= tellMaxAttempts:
		tell, err = h.fail(ctx, tell, tellFailureAttempts)
		return tell, false, err
	}

	tell, ok, err = h.store.ReserveTellDelivery(ctx, id)
	if err != nil || !ok {
		return tell, false, err
	}
	result, err := h.delivery.DeliverTell(ctx, TellDeliveryCommand{
		TellID:         tell.ID,
		InstallationID: tell.InstallationID,
		SpaceID:        h.spaceID,
		Text:           tell.Text,
		Source:         tell.Source,
		IdempotencyKey: tellDeliveryKey(tell.ID),
		ReceivedAt:     tell.ReceivedAt,
		UserTimezone:   h.userZone,
	})
	switch {
	case errors.Is(err, ErrDeliveryDisabled):
		// The host takes no delivery now and sent nothing. The row stays
		// received with no attempt recorded and goes out later in order.
		if released, relErr := h.store.ReleaseTellDelivery(ctx, id); relErr == nil {
			tell = released
		}
		return tell, false, ErrDeliveryDisabled
	case errors.Is(err, ErrDeliveryUnknown) || err == nil && result.Unknown:
		tell, err = h.reconcile(ctx, tell, false)
		if err == nil && tell.State == TellReceived {
			// The host forgot it in between: nothing went out, so a later round sends it.
			tell, err = h.recordTellAttempt(ctx, tell, "not_accepted"), ErrUnavailable
		}
		return tell, true, err
	case err != nil:
		// The answer may have been lost on the way: the next try looks first,
		// after the last send too.
		return h.recordTellAttempt(ctx, tell, failureCode(err)), true, err
	case !result.Accepted:
		return h.recordTellAttempt(ctx, tell, "not_accepted"), true, ErrUnavailable
	}
	delivered, err := h.markDelivered(ctx, id, result.DeliveryID)
	return delivered, true, err
}

func (h *HealthTell) markDelivered(ctx context.Context, id, deliveryID string) (Tell, error) {
	tell, changed, err := h.store.MarkTellDelivered(ctx, id, deliveryID, h.now())
	if err == nil && changed && h.changed != nil {
		h.changed()
	}
	return tell, err
}

func tellDeliveryKey(id string) string { return "health-tell:" + id }

// reconcile looks a reserved row's receipt up and never sends. It returns the
// row delivered, or received and free to send again, or still in doubt with
// ErrDeliveryUnknown; a look-up that fails leaves it in doubt too, and counts.
// A day after it was said, or once every attempt is used, this look-up is the
// last. A used-up row then ends as unconfirmed unless it was accepted: no
// receipt yet does not prove that its last request never arrives.
func (h *HealthTell) reconcile(ctx context.Context, tell Tell, expired bool) (Tell, error) {
	receipt, found, err := h.delivery.TellDeliveryReceipt(ctx, tellDeliveryKey(tell.ID))
	if err != nil {
		log.Printf("health: look up a told sentence's receipt: %v", err)
	}
	switch {
	case err == nil && found && receipt.Accepted:
		return h.markDelivered(ctx, tell.ID, receipt.DeliveryID)
	case expired && err == nil && !found:
		return h.fail(ctx, tell, tellFailureExpired)
	case expired || tell.Attempts >= tellMaxAttempts:
		return h.fail(ctx, tell, tellFailureUnknown)
	case err == nil && !found:
		return h.store.ReleaseTellDelivery(ctx, tell.ID)
	}
	if tell = h.recordTellAttempt(ctx, tell, tellFailureUnknown); tell.Attempts >= tellMaxAttempts {
		return h.fail(ctx, tell, tellFailureUnknown)
	}
	return tell, ErrDeliveryUnknown
}

// fail ends a row for good and keeps its words. A store without the terminal
// state keeps it received.
func (h *HealthTell) fail(ctx context.Context, tell Tell, reason string) (Tell, error) {
	failures, ok := h.store.(tellFailureStore)
	if !ok {
		return tell, nil
	}
	failed, err := failures.MarkTellFailed(ctx, tell.ID, reason, h.now())
	if err != nil {
		return tell, err
	}
	return failed, nil
}

// recordTellAttempt counts one failed try. The next round ends a row that used
// its last.
func (h *HealthTell) recordTellAttempt(ctx context.Context, tell Tell, failure string) Tell {
	if updated, err := h.store.RecordTellAttempt(ctx, tell.ID, failure, h.now()); err == nil {
		return updated
	}
	return tell
}

// DeliverPending walks every inbox page past completed entries and sends
// received ones oldest first. It stops at the first unresolved received row,
// including one still in its retry interval or marked for reconciliation, so a
// newer sentence cannot overtake it. A row that ends as failed does not use up
// limit: the next one has its turn in the same round. Left-over rows are not in line: they are
// passed over, and expire like any other. The caller is the trusted integration's
// worker; this method never starts a goroutine or writes a schedule.
func (h *HealthTell) DeliverPending(ctx context.Context, limit int) (DeliverRound, error) {
	limit = clampPageSize(limit)
	round := DeliverRound{}
	cursor := ""
	for {
		if err := ctx.Err(); err != nil {
			return round, err
		}
		page, err := h.List(ctx, TellQuery{Limit: limit, Cursor: cursor})
		if err != nil {
			return round, err
		}
		for _, tell := range page.Items {
			if tell.State != TellReceived {
				continue
			}
			if !tell.HostReceipt {
				if err := h.expireLeftOver(ctx, tell); err != nil {
					return round, err
				}
				continue
			}
			updated, attempted, err := h.deliverOne(ctx, tell.ID, false)
			if err == nil && updated.State == TellFailed {
				continue
			}
			if attempted {
				round.Attempted++
			}
			if err != nil {
				round.Unknown = errors.Is(err, ErrDeliveryUnknown)
				return round, err
			}
			if updated.State == TellDelivered || updated.State == TellExecuted {
				round.Delivered++
			}
			if !attempted && updated.State == TellReceived {
				// The head is waiting for its retry window or reconciliation.
				// Do not send a later row in this round.
				return round, nil
			}
			if round.Attempted >= limit {
				return round, nil
			}
		}
		if !page.HasMore {
			break
		}
		if page.NextCursor == "" || page.NextCursor == cursor {
			return round, ErrUnavailable
		}
		cursor = page.NextCursor
	}
	return round, nil
}

// expireLeftOver fails a left-over row once it is a day old. An imported row
// that may have gone out keeps its mark instead: nobody can look it up.
func (h *HealthTell) expireLeftOver(ctx context.Context, tell Tell) error {
	if tell.ReconcileRequired || h.now().Sub(tell.ReceivedAt) < tellPendingTTL {
		return nil
	}
	_, err := h.fail(ctx, tell, tellFailureExpired)
	return err
}

// DeliverRound summarizes one worker pass.
type DeliverRound struct {
	Attempted int  `json:"attempted"`
	Delivered int  `json:"delivered"`
	Unknown   bool `json:"unknown"`
}

func failureCode(err error) string {
	switch {
	case errors.Is(err, ErrOffline):
		return "offline"
	case errors.Is(err, ErrPermission):
		return "permission"
	case errors.Is(err, ErrDeliveryUnknown):
		return "delivery_unknown"
	default:
		return "unavailable"
	}
}

// tellError maps domain failures to protocol errors for tools and actions.
func tellError(err error) error {
	var unavailable *UnavailableError
	switch {
	case errors.As(err, &unavailable):
		return &ext.Error{Code: "unavailable", Message: string(unavailable.Availability)}
	case errors.Is(err, ErrUnverifiedCaller), errors.Is(err, ErrSpaceMismatch), errors.Is(err, ErrSessionMismatch):
		return &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: "verified caller context required"}
	case errors.Is(err, ErrApproval), errors.Is(err, ErrWriteDenied):
		return &ext.Error{Code: wire.ErrorCodePermissionDenied, Message: "write approval required"}
	case errors.Is(err, ErrNotFound):
		return &ext.Error{Code: "not_found", Message: "not found"}
	case errors.Is(err, ErrInvalidTransition):
		return &ext.Error{Code: "conflict", Message: "invalid state transition"}
	case errors.Is(err, ErrInvalidQuery):
		return &ext.Error{Code: "invalid_params", Message: "invalid request"}
	default:
		return err
	}
}
