package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/webpush"
)

const (
	// WebPushKeysSetting holds the hub's VAPID key pair (webpush.Keys), made the first time a browser asks for it.
	WebPushKeysSetting = "hub.web_push.vapid"
	// WebPushSubsSetting holds the subscriptions ([]Subscription), written whole.
	WebPushSubsSetting = "hub.web_push.subscriptions"
	// WebPushMax is how many browsers a hub pushes to; one more drops the one that renewed longest ago.
	WebPushMax = 32
	// WebPushSubject is the VAPID sub claim, where a push service may reach the sender: the project, never the user.
	WebPushSubject = "https://github.com/nwverse/persona"
	// WebPushErrorMax bounds what a push service's answer is kept as.
	WebPushErrorMax = 200
	// WebPushTimeout bounds one POST to a push service.
	WebPushTimeout = 15 * time.Second

	defaultWebPushStoreTimeout = 5 * time.Second
)

var (
	// ErrWebPushOwned reports that the device's subscription belongs to another credential and the request does not
	// hold its endpoint.
	ErrWebPushOwned = errors.New("web push: another device's subscription")
	// ErrWebPushRetired reports that a queued or retried delivery's subscription is no longer current.
	ErrWebPushRetired = errors.New("web push subscription is no longer current")
	// ErrCredentialRevoked is returned when a push registration, prefs update, or web push subscription
	// races with or follows revocation of its authenticating credential.
	ErrCredentialRevoked = errors.New("credential revoked")
)

// Subscription is one browser's subscription, as persisted and answered by the hub. It is an alias to an unexported
// wire shape so this package adds no exported-field record.
type Subscription = subscription

type subscription struct {
	Device     string    `json:"device"`
	Credential string    `json:"credential,omitempty"`
	Endpoint   string    `json:"endpoint"`
	P256DH     string    `json:"p256dh"`
	Auth       string    `json:"auth"`
	Key        string    `json:"key"`
	Locale     string    `json:"locale,omitempty"`
	Features   []string  `json:"features,omitempty"`
	Browser    string    `json:"browser,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// Delivery is how the last push to a browser went; in memory, as a phone's push failure is.
type Delivery = delivery

type delivery struct {
	OKAt     *time.Time `json:"last_ok_at,omitempty"`
	FailedAt *time.Time `json:"failed_at,omitempty"`
	Status   int        `json:"status,omitempty"`
	Error    string     `json:"error,omitempty"`
}

// WebPushStore is the narrow settings persistence port used by WebPusher.
type WebPushStore interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
}

// WebPusherConfig wires a WebPusher to its persistence, write-quiesce gate, revocation check, DR quarantine
// predicate, clock and HTTP client. It is an alias to an unexported struct so this package adds no exported-field
// record.
type WebPusherConfig = webPusherConfig

type webPusherConfig struct {
	Store         func() WebPushStore
	WriteGate     func() WriteGate
	Logf          func(string, ...any)
	Now           func() time.Time
	Client        *http.Client
	CheckEndpoint func(string) (string, error)
	RetryWaits    []time.Duration
	IsRevoked     func(credential string) bool
	DRQuarantined func() bool
	StoreTimeout  time.Duration
}

// webPushSubscription identifies one subscription's delivery queue. An endpoint rotation is a new queue: an old push
// service that is slow or no longer answers cannot hold up the browser's replacement endpoint.
type webPushSubscription struct {
	device   string
	endpoint string
}

// webPushQueued is one dispatch. done closes only after its complete delivery attempt, including all of its retries.
type webPushQueued struct {
	card      CardLog
	sub       Subscription
	gen       uint64
	plaintext []byte
	message   webpush.Message
	done      chan struct{}
}

// WebPusher owns the stateful browser Web Push runtime: VAPID key cache and persistence, subscription table,
// in-memory delivery outcomes, deferred dead-subscription forgets, registration epoch fencing, and per-subscription
// FIFO delivery queues.
//
// Lock order is strictly:
//   - keyMu -> writeGate (quiesce.mu) -> mu (onPaused callback)
//   - writeGate -> saveMu -> mu
//   - mu -> queueMu (leaf)
//
// All fields are unexported and independent of Pusher and LiveActivity locks.
type WebPusher struct {
	storeFn       func() WebPushStore
	writeGateFn   func() WriteGate
	logf          func(string, ...any)
	isRevokedFn   func(credential string) bool
	drQuarantined func() bool
	storeTimeout  time.Duration

	keyMu sync.Mutex // making the key: one at a time
	keys  webpush.Keys

	saveMu sync.Mutex // one write of the list at a time, the latest state

	mu             sync.Mutex
	now            func() time.Time
	client         *http.Client
	check          func(string) (string, error)
	retryWaits     []time.Duration
	sent           func(device string, status int, err error)
	subs           map[string]Subscription // by device
	last           map[string]Delivery
	regEpochs      EpochFence
	pendingForgets PendingForgets[Subscription]
	// pendingPushes holds per-subscription queue heads deferred while a
	// snapshot pause prevented creating the hub's first VAPID key; each entry's
	// done channel stays open until replayed so newer dispatches cannot overtake it.
	pendingPushes []*webPushQueued

	queueMu sync.Mutex
	tails   map[webPushSubscription]*webPushQueued // the last dispatch queued for each browser endpoint

	forgetsWG sync.WaitGroup
}

// NewWebPusher builds a WebPusher and loads any persisted subscriptions and VAPID key from the configured store.
func NewWebPusher(cfg WebPusherConfig) *WebPusher {
	logf := cfg.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	client := cfg.Client
	if client == nil {
		client = &http.Client{Timeout: WebPushTimeout}
	}
	check := cfg.CheckEndpoint
	if check == nil {
		check = webpush.CheckEndpoint
	}
	retryWaits := []time.Duration{time.Second, 4 * time.Second}
	if cfg.RetryWaits != nil {
		retryWaits = slices.Clone(cfg.RetryWaits)
	}
	storeTimeout := cfg.StoreTimeout
	if storeTimeout <= 0 {
		storeTimeout = defaultWebPushStoreTimeout
	}
	w := &WebPusher{
		storeFn:       cfg.Store,
		writeGateFn:   cfg.WriteGate,
		logf:          logf,
		isRevokedFn:   cfg.IsRevoked,
		drQuarantined: cfg.DRQuarantined,
		storeTimeout:  storeTimeout,
		now:           now,
		client:        client,
		check:         check,
		retryWaits:    retryWaits,
		subs:          map[string]Subscription{},
		last:          map[string]Delivery{},
		tails:         map[webPushSubscription]*webPushQueued{},
	}
	store := w.currentStore()
	if store == nil {
		return w
	}
	ctx, cancel := context.WithTimeout(context.Background(), w.storeTimeout)
	defer cancel()
	var list []Subscription
	if _, err := store.Setting(ctx, WebPushSubsSetting, &list); err != nil {
		w.logf("web push: subscriptions: %v", err)
	}
	for _, s := range list {
		if s.Device != "" && s.Endpoint != "" {
			w.subs[s.Device] = s
		}
	}
	var keys webpush.Keys
	if ok, err := store.Setting(ctx, WebPushKeysSetting, &keys); err != nil {
		w.logf("web push: key: %v", err)
	} else if ok && keys.Valid() {
		w.keys = keys
	}
	return w
}

func webSubSubscription(s Subscription) webpush.Subscription {
	return webpush.Subscription{Endpoint: s.Endpoint, P256DH: s.P256DH, Auth: s.Auth}
}

func sameWebRegistration(s, other Subscription) bool {
	return s.UpdatedAt.Equal(other.UpdatedAt) && s.Credential == other.Credential &&
		webSubSubscription(s) == webSubSubscription(other) && s.Key == other.Key
}

func (w *WebPusher) currentStore() WebPushStore {
	if w == nil || w.storeFn == nil {
		return nil
	}
	return w.storeFn()
}

func (w *WebPusher) writeGate() WriteGate {
	if w == nil || w.writeGateFn == nil {
		return WriteGate{}
	}
	return w.writeGateFn()
}

func (w *WebPusher) isDRQuarantined() bool {
	return w != nil && w.drQuarantined != nil && w.drQuarantined()
}

// IsRevoked reports whether credential has been revoked.
func (w *WebPusher) IsRevoked(credential string) bool {
	return w != nil && credential != "" && w.isRevokedFn != nil && w.isRevokedFn(credential)
}

func (w *WebPusher) currentLocked(s Subscription) bool {
	cur, ok := w.subs[s.Device]
	return ok && sameWebRegistration(cur, s) && !w.IsRevoked(s.Credential)
}

func (w *WebPusher) isCurrentRegistration(s Subscription, gen uint64, checkGen bool) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.currentLocked(s) {
		return false
	}
	return !checkGen || w.regEpochs.Matches(s.Device, gen)
}

func (w *WebPusher) nowTime() time.Time {
	w.mu.Lock()
	fn := w.now
	w.mu.Unlock()
	if fn == nil {
		return time.Now()
	}
	return fn()
}

func (w *WebPusher) httpClient() *http.Client {
	w.mu.Lock()
	c := w.client
	w.mu.Unlock()
	return c
}

func (w *WebPusher) checkFunc() func(string) (string, error) {
	if w == nil {
		return webpush.CheckEndpoint
	}
	w.mu.Lock()
	fn := w.check
	w.mu.Unlock()
	if fn == nil {
		return webpush.CheckEndpoint
	}
	return fn
}

func (w *WebPusher) retrySchedule() []time.Duration {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	waits := w.retryWaits
	w.mu.Unlock()
	return waits
}

// SetClock overrides the time source used for timestamps and VAPID tokens.
func (w *WebPusher) SetClock(now func() time.Time) {
	if w == nil {
		return
	}
	if now == nil {
		now = time.Now
	}
	w.mu.Lock()
	w.now = now
	w.mu.Unlock()
}

// SetHTTPClient replaces the HTTP client used to POST to push services.
func (w *WebPusher) SetHTTPClient(c *http.Client) {
	if w == nil || c == nil {
		return
	}
	w.mu.Lock()
	w.client = c
	w.mu.Unlock()
}

// SetEndpointChecker replaces the push-service endpoint validator.
func (w *WebPusher) SetEndpointChecker(fn func(string) (string, error)) {
	if w == nil {
		return
	}
	if fn == nil {
		fn = webpush.CheckEndpoint
	}
	w.mu.Lock()
	w.check = fn
	w.mu.Unlock()
}

// EndpointChecker returns the current endpoint validator function.
func (w *WebPusher) EndpointChecker() func(string) (string, error) {
	return w.checkFunc()
}

// CheckEndpoint vets an endpoint with the configured validator.
func (w *WebPusher) CheckEndpoint(endpoint string) (string, error) {
	return w.checkFunc()(endpoint)
}

// SetRetryWaits sets the backoff delays between retryable push failures.
func (w *WebPusher) SetRetryWaits(waits []time.Duration) {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.retryWaits = slices.Clone(waits)
	w.mu.Unlock()
}

// SetOnSent registers a callback notified after each push attempt is noted.
func (w *WebPusher) SetOnSent(fn func(device string, status int, err error)) {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.sent = fn
	w.mu.Unlock()
}

// TestTimeout bounds one synchronous test push, including its configured retries.
func (w *WebPusher) TestTimeout() time.Duration {
	return WebPushTimeout*time.Duration(len(w.retrySchedule())+1) + 5*time.Second
}

// PendingPushCount reports how many first-key dispatches are currently deferred for resume replay.
func (w *WebPusher) PendingPushCount() int {
	if w == nil {
		return 0
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.pendingPushes)
}

// PendingForgetCount reports how many dead-subscription forgets are currently deferred for resume replay.
func (w *WebPusher) PendingForgetCount() int {
	if w == nil {
		return 0
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.pendingForgets.items)
}

// ActiveQueueCount reports how many per-subscription FIFO queues currently hold an in-flight or deferred dispatch.
func (w *WebPusher) ActiveQueueCount() int {
	if w == nil {
		return 0
	}
	w.queueMu.Lock()
	defer w.queueMu.Unlock()
	return len(w.tails)
}

// WaitForgets blocks until any background dead-subscription forget replay goroutines launched by ResumeWrites finish.
func (w *WebPusher) WaitForgets() {
	if w == nil {
		return
	}
	w.forgetsWG.Wait()
}

// Key is the hub's VAPID key pair, made and stored the first time it is needed. A pair another hub process stored
// meanwhile (blue-green) wins over the one made here: what is stored is what is read back.
func (w *WebPusher) Key(ctx context.Context) (webpush.Keys, error) {
	keys, _, err := w.keyOrDefer(ctx, nil)
	return keys, err
}

func (w *WebPusher) keyOrDefer(ctx context.Context, onPaused func()) (webpush.Keys, bool, error) {
	if w == nil {
		return webpush.Keys{}, false, errors.New("web push: no pusher")
	}
	w.keyMu.Lock()
	defer w.keyMu.Unlock()
	if w.keys.Valid() {
		return w.keys, false, nil
	}
	store := w.currentStore()
	if store != nil {
		var stored webpush.Keys
		if ok, err := store.Setting(ctx, WebPushKeysSetting, &stored); err != nil {
			return webpush.Keys{}, false, err
		} else if ok && stored.Valid() {
			w.keys = stored
			return stored, false, nil
		}
		release, ok := w.writeGate().AcquireOrDefer(ctx, onPaused)
		if !ok {
			if onPaused != nil {
				return webpush.Keys{}, true, nil
			}
			return webpush.Keys{}, false, i18n.Err("hub-selfupdate.err_quiesced")
		}
		defer release()
	}
	made, err := webpush.NewKeys()
	if err != nil {
		return webpush.Keys{}, false, err
	}
	if store != nil {
		if err := store.PutSetting(ctx, WebPushKeysSetting, made); err != nil {
			return webpush.Keys{}, false, err
		}
		var stored webpush.Keys
		if ok, err := store.Setting(ctx, WebPushKeysSetting, &stored); err == nil && ok && stored.Valid() {
			made = stored
		}
	}
	w.keys = made
	w.logf("web push: made the VAPID key")
	return made, false, nil
}

// ResumeWrites replays subscription drops and first-key dispatches deferred
// while a snapshot paused writes.
func (w *WebPusher) ResumeWrites() {
	if w == nil {
		return
	}
	w.mu.Lock()
	forgets := w.pendingForgets.Take()
	pushes := w.pendingPushes
	w.pendingPushes = nil
	w.mu.Unlock()
	for _, queued := range pushes {
		key := webPushSubscription{device: queued.sub.Device, endpoint: queued.sub.Endpoint}
		go w.runQueued(key, nil, queued)
	}
	if len(forgets) == 0 {
		return
	}
	w.forgetsWG.Add(1)
	go func() {
		defer w.forgetsWG.Done()
		for _, f := range forgets {
			w.forgetIfCurrentAt(f)
		}
	}()
}

// CurrentKey returns the cached VAPID public key, or "" if none has been loaded or created yet.
func (w *WebPusher) CurrentKey() string {
	if w == nil {
		return ""
	}
	w.keyMu.Lock()
	defer w.keyMu.Unlock()
	return w.keys.Public
}

// List returns every subscription, in no order.
func (w *WebPusher) List() []Subscription {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Collect(maps.Values(w.subs))
}

// Get returns device's subscription if present.
func (w *WebPusher) Get(device string) (Subscription, bool) {
	if w == nil {
		return Subscription{}, false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	s, ok := w.subs[device]
	return s, ok
}

// save stores the list change makes of the current one, then makes it current: a write that fails changes nothing.
// change returns false to store nothing.
func (w *WebPusher) save(change func(map[string]Subscription) bool) error {
	return w.saveChecked(func(next map[string]Subscription) (bool, error) {
		return change(next), nil
	}, nil)
}

// saveChecked holds saveMu continuously across cloning the current list, mutating it, persisting to the store,
// running an optional postWriteCheck before publishing w.subs (rolling back the store to prev on rejection), and
// finally updating w.subs.
func (w *WebPusher) saveChecked(change func(map[string]Subscription) (bool, error), postWriteCheck func() error) error {
	w.saveMu.Lock()
	defer w.saveMu.Unlock()
	w.mu.Lock()
	prev := maps.Clone(w.subs)
	w.mu.Unlock()
	next := maps.Clone(prev)
	ok, err := change(next)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	store := w.currentStore()
	put := func(subs map[string]Subscription) error {
		if store == nil {
			return nil
		}
		list := slices.SortedFunc(maps.Values(subs), func(a, b Subscription) int { return strings.Compare(a.Device, b.Device) })
		ctx, cancel := context.WithTimeout(context.Background(), w.storeTimeout)
		err := store.PutSetting(ctx, WebPushSubsSetting, list)
		cancel()
		return err
	}
	if err := put(next); err != nil {
		w.logf("web push: save subscriptions: %v", err)
		return err
	}
	if postWriteCheck != nil {
		if err := postWriteCheck(); err != nil {
			if rerr := put(prev); rerr != nil {
				w.logf("web push: rollback subscriptions: %v", rerr)
			}
			return err
		}
	}
	w.mu.Lock()
	for id := range w.subs {
		if _, ok := next[id]; !ok {
			w.regEpochs.Advance(id)
		}
	}
	for id := range w.last {
		if _, ok := next[id]; !ok {
			delete(w.last, id)
		}
	}
	for id, s := range next {
		cur, ok := w.subs[id]
		if !ok || !sameWebRegistration(cur, s) {
			w.regEpochs.Advance(id)
		}
		if ok && cur.Endpoint != s.Endpoint {
			delete(w.last, id) // a new subscription starts clean
		}
	}
	w.subs = next
	w.mu.Unlock()
	return nil
}

// Subscribe keeps s for its device. A subscription made with another credential is replaced only by a request that
// presents its endpoint (the same browser, signed in again); at WebPushMax the one renewed longest ago goes.
func (w *WebPusher) Subscribe(s Subscription) error {
	s.UpdatedAt = w.nowTime().UTC()
	return w.saveChecked(func(next map[string]Subscription) (bool, error) {
		if w.IsRevoked(s.Credential) {
			return false, ErrCredentialRevoked
		}
		cur, had := next[s.Device]
		if had && cur.Credential != "" && cur.Credential != s.Credential && cur.Endpoint != s.Endpoint {
			return false, ErrWebPushOwned
		}
		s.CreatedAt = s.UpdatedAt
		if had && cur.Endpoint == s.Endpoint {
			s.CreatedAt = cur.CreatedAt
		}
		// One browser's subscription is one row: the same endpoint under another device id (its storage was cleared) goes.
		for id, other := range next {
			if id != s.Device && other.Endpoint == s.Endpoint {
				delete(next, id)
			}
		}
		next[s.Device] = s
		for len(next) > WebPushMax {
			oldest := ""
			for id, other := range next {
				if id != s.Device && (oldest == "" || other.UpdatedAt.Before(next[oldest].UpdatedAt) ||
					(other.UpdatedAt.Equal(next[oldest].UpdatedAt) && id < oldest)) {
					oldest = id
				}
			}
			w.logf("web push: %d browsers, dropping %s", len(next), next[oldest].Browser)
			delete(next, oldest)
		}
		return true, nil
	}, func() error {
		if w.IsRevoked(s.Credential) {
			return ErrCredentialRevoked
		}
		return nil
	})
}

// saveErr is save with a change that may refuse (its error, nothing stored).
func (w *WebPusher) saveErr(change func(map[string]Subscription) (bool, error)) error {
	return w.saveChecked(change, nil)
}

// Unsubscribe drops device's subscription for credential (or for whoever presents its endpoint). ok false: there was
// none.
func (w *WebPusher) Unsubscribe(device, credential, endpoint string) (bool, error) {
	found := false
	err := w.saveErr(func(next map[string]Subscription) (bool, error) {
		cur, had := next[device]
		if !had {
			return false, nil
		}
		if cur.Credential != "" && cur.Credential != credential && (endpoint == "" || endpoint != cur.Endpoint) {
			return false, ErrWebPushOwned
		}
		found = true
		delete(next, device)
		return true, nil
	})
	return found, err
}

// SignedOut drops the subscriptions a revoked credential made.
func (w *WebPusher) SignedOut(credential string) {
	if w == nil || credential == "" {
		return
	}
	_ = w.save(func(next map[string]Subscription) bool {
		gone := false
		for id, s := range next {
			if s.Credential == credential {
				delete(next, id)
				gone = true
			}
		}
		return gone
	})
	w.mu.Lock()
	w.pendingForgets.Prune(func(s Subscription) bool { return s.Credential == credential })
	w.mu.Unlock()
}

// ForgetIfCurrent drops a subscription the push service says is no more, while it is still that one.
func (w *WebPusher) ForgetIfCurrent(s Subscription) {
	w.forgetIfCurrentEpoch(s, 0, false)
}

func (w *WebPusher) forgetIfCurrentEpoch(s Subscription, gen uint64, checkGen bool) {
	w.mu.Lock()
	still := w.currentLocked(s) && (!checkGen || w.regEpochs.Matches(s.Device, gen))
	if still && !checkGen {
		gen = w.regEpochs.Current(s.Device)
	}
	w.mu.Unlock()
	if !still {
		return
	}
	w.forgetIfCurrentAt(NewDeferredForget(s, gen))
}

func (w *WebPusher) forgetIfCurrentAt(f DeferredForget[Subscription]) {
	s := f.Target()
	release, ok := w.writeGate().AcquireOrDefer(context.Background(), func() {
		w.mu.Lock()
		w.pendingForgets.AddIfCurrent(&w.regEpochs, s.Device, f)
		w.mu.Unlock()
	})
	if !ok {
		return
	}
	defer release()
	dropped := false
	_ = w.save(func(next map[string]Subscription) bool {
		w.mu.Lock()
		epochOK := w.regEpochs.Matches(s.Device, f.Epoch())
		w.mu.Unlock()
		if !epochOK {
			return false
		}
		cur, ok := next[s.Device]
		if dropped = ok && sameWebRegistration(cur, s); dropped {
			delete(next, s.Device)
		}
		return dropped
	})
	if dropped {
		w.logf("web push %s: the push service says the subscription is gone; dropped", cmp.Or(s.Browser, s.Device))
	}
}

// Delivery returns how the last push to device went.
func (w *WebPusher) Delivery(device string) Delivery {
	if w == nil {
		return Delivery{}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.last[device]
}

// Noted records how a push to s went (status 0 with err: the network's error).
func (w *WebPusher) Noted(s Subscription, status int, err error) {
	w.notedAt(s, 0, false, status, err)
}

func (w *WebPusher) notedAt(s Subscription, gen uint64, checkGen bool, status int, err error) {
	at := w.nowTime().UTC()
	w.mu.Lock()
	if cur, ok := w.subs[s.Device]; ok && sameWebRegistration(cur, s) && (!checkGen || w.regEpochs.Matches(s.Device, gen)) {
		d := w.last[s.Device]
		if err == nil {
			d.OKAt, d.FailedAt, d.Status, d.Error = &at, nil, status, ""
		} else {
			d.FailedAt, d.Status, d.Error = &at, status, clipWebPushError(err.Error())
		}
		w.last[s.Device] = d
	}
	sent := w.sent
	w.mu.Unlock()
	if sent != nil {
		sent(s.Device, status, err)
	}
}

// Push posts plaintext to s, tried again after each configured retry wait while the failure may pass. It returns the
// push service's status (0: none came) and, when it did not take it, why. A subscription that is gone is dropped.
func (w *WebPusher) Push(ctx context.Context, s Subscription, plaintext []byte, m webpush.Message) (int, error) {
	status, _, err := w.deliverAt(ctx, s, 0, false, plaintext, m, nil, CardLog{})
	return status, err
}

func (w *WebPusher) deliverAt(ctx context.Context, s Subscription, gen uint64, checkGen bool, plaintext []byte, m webpush.Message, onPaused func(), card CardLog) (int, bool, error) {
	if w.isDRQuarantined() {
		card.Record("web_push", "failed", "prepare_failed")
		return 0, false, errors.New("hub is in DR quarantine safe mode")
	}
	if !checkGen {
		w.mu.Lock()
		if w.currentLocked(s) {
			gen = w.regEpochs.Current(s.Device)
			checkGen = true
		}
		w.mu.Unlock()
	}
	if !w.isCurrentRegistration(s, gen, checkGen) {
		w.notedAt(s, gen, checkGen, -1, ErrWebPushRetired)
		card.Record("web_push", "failed", "registration_changed")
		return -1, false, ErrWebPushRetired
	}
	keys, deferred, err := w.keyOrDefer(ctx, onPaused)
	if deferred {
		return 0, true, nil
	}
	if err != nil {
		w.notedAt(s, gen, checkGen, 0, err)
		card.Record("web_push", "failed", "prepare_failed")
		return 0, false, err
	}
	if s.Key != "" && s.Key != keys.Public {
		err := errors.New("subscribed with another key")
		w.notedAt(s, gen, checkGen, 0, err)
		card.Record("web_push", "failed", "prepare_failed")
		return 0, false, err
	}
	status, err := w.postOnceAt(ctx, s, gen, checkGen, keys, plaintext, m)
	card.Response("web_push", status)
retry:
	for _, wait := range w.retrySchedule() {
		if err == nil || !webpush.Retryable(status) || ctx.Err() != nil {
			break
		}
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			break retry
		}
		status, err = w.postOnceAt(ctx, s, gen, checkGen, keys, plaintext, m)
		card.Response("web_push", status)
	}
	if webpush.Gone(status) {
		w.forgetIfCurrentEpoch(s, gen, checkGen) // before notedAt: what it tells (tests) finds the subscription gone
		w.notedAt(s, gen, checkGen, status, err)
		return status, false, err
	}
	w.notedAt(s, gen, checkGen, status, err)
	if err != nil {
		w.logf("web push %s: %v", cmp.Or(s.Browser, s.Device), err)
	}
	return status, false, err
}

func (w *WebPusher) postOnceAt(ctx context.Context, s Subscription, gen uint64, checkGen bool, keys webpush.Keys, plaintext []byte, m webpush.Message) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if _, err := w.checkFunc()(s.Endpoint); err != nil {
		return -1, err // not a status: an endpoint refused is not tried again
	}
	req, err := webpush.NewRequest(ctx, webSubSubscription(s), keys, WebPushSubject, plaintext, m, w.nowTime())
	if err != nil {
		return -1, err
	}
	// The FIFO wait and retry delays can outlive the signed-in browser.
	if !w.isCurrentRegistration(s, gen, checkGen) {
		return -1, ErrWebPushRetired
	}
	resp, err := w.httpClient().Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	text, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if resp.StatusCode/100 == 2 {
		return resp.StatusCode, nil
	}
	return resp.StatusCode, fmt.Errorf("%d %s", resp.StatusCode, strings.TrimSpace(string(text)))
}

// Dispatch sends plaintext to s in the background, the delivery bounded by WebPushTimeout and its retries. Dispatches
// to one subscription run in FIFO order, including the whole retry loop; different subscriptions stay concurrent.
func (w *WebPusher) Dispatch(s Subscription, plaintext []byte, m webpush.Message) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.dispatchLocked(s, plaintext, m, CardLog{})
}

// DispatchCurrent atomically checks that s is still the active, unrevoked registration under w.mu and reserves its
// FIFO queue slot before any concurrent retirement or replacement can invalidate this decision.
func (w *WebPusher) DispatchCurrent(s Subscription, plaintext []byte, m webpush.Message) bool {
	return w.DispatchCard(CardLog{}, s, plaintext, m)
}

func (w *WebPusher) DispatchCard(card CardLog, s Subscription, plaintext []byte, m webpush.Message) bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.currentLocked(s) {
		return false
	}
	w.dispatchLocked(s, plaintext, m, card)
	return true
}

// dispatchLocked queues one dispatch while w.mu is held, keeping lock order strictly w.mu -> w.queueMu.
func (w *WebPusher) dispatchLocked(s Subscription, plaintext []byte, m webpush.Message, card CardLog) {
	if w.isDRQuarantined() {
		return
	}
	key := webPushSubscription{device: s.Device, endpoint: s.Endpoint}
	queued := &webPushQueued{card: card, sub: s, gen: w.regEpochs.Current(s.Device), plaintext: plaintext, message: m, done: make(chan struct{})}
	// Append before starting the worker: a later dispatch must see this tail even if this worker has not run yet.
	w.queueMu.Lock()
	previous := w.tails[key]
	w.tails[key] = queued
	w.queueMu.Unlock()
	go w.runQueued(key, previous, queued)
}

func (w *WebPusher) runQueued(key webPushSubscription, previous, queued *webPushQueued) {
	enqueued := false
	defer func() {
		if enqueued {
			// Keep queued.done open and queued in w.tails[key] only when queued
			// is actually enqueued for ResumeWrites replay; a stale/revoked
			// dispatch dropped in onPaused must close done and clear tails.
			return
		}
		close(queued.done)
		w.queueMu.Lock()
		if w.tails[key] == queued { // a newer dispatch owns the queue now; its completion cleans it up
			delete(w.tails, key)
		}
		w.queueMu.Unlock()
	}()
	if previous != nil {
		<-previous.done
	}
	// Queued waiting is not part of the delivery's timeout. Cancellation, Gone and every other non-deferred return
	// still close done above, allowing the next dispatch to proceed.
	ctx, cancel := context.WithTimeout(context.Background(), WebPushTimeout*time.Duration(len(w.retrySchedule())+1)+10*time.Second)
	defer cancel()
	_, deferred, _ := w.deliverAt(ctx, queued.sub, queued.gen, true, queued.plaintext, queued.message, func() {
		w.mu.Lock()
		if w.currentLocked(queued.sub) && w.regEpochs.Matches(queued.sub.Device, queued.gen) {
			w.pendingPushes = append(w.pendingPushes, queued)
			enqueued = true
		}
		w.mu.Unlock()
	}, queued.card)
	if deferred && !enqueued {
		w.notedAt(queued.sub, queued.gen, true, -1, ErrWebPushRetired)
	}
}

// clipWebPushError keeps a push service's answer to one line of WebPushErrorMax bytes.
func clipWebPushError(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= WebPushErrorMax {
		return s
	}
	cut := WebPushErrorMax
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}
