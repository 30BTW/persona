package hub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apns"
	"github.com/nwverse/persona/server/internal/db"
	pushapp "github.com/nwverse/persona/server/internal/hub/push/app"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/pushcrypto"
	"github.com/nwverse/persona/server/internal/relayproto"
)

// sendDirect posts one push straight to APNs, tried again after each of p.retryWaits while the failure may pass: a
// network error (the dead connection is dropped by apns.Send, so the next try dials a new one) or APNs' 429 / 5xx. Its
// other answers (400, 403, 410…) stand. As for the relay (#2150): one blip used to lose the push (#3989). The same
// apns-collapse-id makes a push that did land twice show once. Callers run it in their own goroutine.
func (p *Pusher) sendDirect(d Device, r apns.Request) (apns.Result, error) {
	return p.sendDirectWithRetry(d, r, p.retryWaits, 0, pushapp.CardLog{})
}

func (p *Pusher) sendDirectWithRetry(d Device, r apns.Request, waits []time.Duration, budget time.Duration, log pushapp.CardLog) (apns.Result, error) {
	p.sendMu.RLock()
	defer p.sendMu.RUnlock()
	if !p.currentPushTarget(d) {
		log.Record("apns", "failed", "registration_changed")
		return apns.Result{}, errRegistrationChanged
	}
	var res apns.Result
	var err error
	tries, changed := pushapp.Retry(waits, budget, p.now(), p.now, p.sleepFor, func() bool { return p.currentPushTarget(d) }, func() bool {
		res, err = p.direct.Send(context.Background(), r)
		log.Response("apns", res.Status)
		return (err != nil || directRetryable(res.Status)) && !errors.Is(err, apns.ErrInvalidDeviceToken)
	})
	if changed {
		log.Record("apns", "failed", "registration_changed")
		return apns.Result{}, errRegistrationChanged
	}
	switch {
	case err != nil:
		p.pushedAs(d, r.PushType, err)
	case res.Status != 200 && !res.Gone():
		p.pushedAs(d, r.PushType, fmt.Errorf("APNs %d %s", res.Status, res.Reason))
	case res.Status == 200:
		p.pushedAs(d, r.PushType, nil)
	}
	if tries > 1 {
		if err == nil && res.Status == 200 {
			p.logf("apns %s: %s push went through on try %d", d.Name, r.PushType, tries)
		} else if err != nil {
			err = fmt.Errorf("%w (%d tries)", err, tries)
		}
	}
	return res, err
}

// directRetryable: APNs' answer is one that may pass (too many requests, its own trouble).
func directRetryable(status int) bool {
	return status == http.StatusTooManyRequests || status >= 500
}

type relayResult struct{ gone bool }

// errNotSent marks a push that never left the hub (sendFailure).
var errNotSent = errors.New("push not sent")

// errRelayOff: office network mode never posts to a relay (Pusher.privateOnly).
var errRelayOff = fmt.Errorf("%w: office network mode pushes only with the hub's own APNs key", errNotSent)

var errRegistrationChanged = fmt.Errorf("%w: push registration changed before dispatch", errNotSent)

// relayRefusal is the relay's answer to a push it did not take: a status other than 200 and 410 (postRelayOnce).
type relayRefusal struct {
	status      int
	msg, reason string
}

func (e *relayRefusal) Error() string { return fmt.Sprintf("%d %s %s", e.status, e.msg, e.reason) }

// postRelay hands one push to the device's relay (relayproto.PushRequest, docs/operations/push-relay.md "API"). A grant the relay
// no longer takes (its secret was replaced) is renewed once with the device's token, which the hub already has. A
// failure that may pass is tried again (postRelayRetrying): one dropped connection used to lose the push (#2150).
func (p *Pusher) postRelay(d Device, req relayproto.PushRequest) (res relayResult, err error) {
	return p.postRelayWithRetry(d, req, p.retryWaits, 0)
}

func (p *Pusher) postRelayWithRetry(d Device, req relayproto.PushRequest, waits []time.Duration, budget time.Duration) (res relayResult, err error) {
	return p.postRelayLogged(d, req, waits, budget, pushapp.CardLog{})
}

func (p *Pusher) postRelayLogged(d Device, req relayproto.PushRequest, waits []time.Duration, budget time.Duration, log pushapp.CardLog) (res relayResult, err error) {
	p.sendMu.RLock()
	defer p.sendMu.RUnlock()
	if !p.currentPushTarget(d) {
		log.Record("relay", "failed", "registration_changed")
		return res, errRegistrationChanged
	}
	defer func() {
		if !res.gone && !errors.Is(err, errRegistrationChanged) {
			p.pushedAs(d, req.Type, err)
		}
	}()
	started := p.now()
	res, status, err := p.postRelayRetryingWith(d, req, waits, budget, started, log)
	if status != http.StatusUnauthorized {
		return res, err
	}
	d, rerr := p.renewGrant(d)
	if unstored := (*unstoredGrant)(nil); errors.As(rerr, &unstored) {
		d.RelayGrant = unstored.grant // this push still goes: it may be the one that says the database is down
	} else if rerr != nil {
		return res, fmt.Errorf("%w; renewing the grant: %v", err, rerr)
	}
	res, _, err = p.postRelayRetryingWith(d, req, waits, budget, started, log)
	return res, err
}

// postRelayRetrying is postRelayOnce, tried again after each of p.retryWaits while the failure is one that may pass
// (relayRetryable). Its callers each run in their own goroutine, so the waits hold up nothing else; a Live Activity
// update that lands late is harmless, as its aps.timestamp makes iOS drop it behind a newer one.
func (p *Pusher) postRelayRetrying(d Device, req relayproto.PushRequest) (relayResult, int, error) {
	return p.postRelayRetryingWith(d, req, p.retryWaits, 0, p.now(), pushapp.CardLog{})
}

func (p *Pusher) postRelayRetryingWith(d Device, req relayproto.PushRequest, waits []time.Duration, budget time.Duration, started time.Time, log pushapp.CardLog) (relayResult, int, error) {
	var res relayResult
	var status int
	var err, first error
	tries, changed := pushapp.Retry(waits, budget, started, p.now, p.sleepFor, func() bool { return p.currentPushTarget(d) }, func() bool {
		res, status, err = p.postRelayOnce(d, req)
		log.Response("relay", status)
		if first == nil {
			first = err
		}
		return err != nil && relayRetryable(status)
	})
	if changed {
		log.Record("relay", "failed", "registration_changed")
		return relayResult{}, -1, errRegistrationChanged
	}
	switch {
	case tries == 1:
	case err == nil:
		p.logf("relay %s: %s push went through on try %d, after %v", d.Name, req.Type, tries, first)
	default:
		err = fmt.Errorf("%w (%d tries)", err, tries)
	}
	return res, status, err
}

// relayRetryable: a failure worth another try. That is the network's (no status: a TLS handshake or connection that
// timed out, a reset) or the relay's 5xx and 429; any other status is the relay's answer and stands.
func relayRetryable(status int) bool {
	return status == 0 || status == http.StatusTooManyRequests || status >= 500
}

func (p *Pusher) postRelayOnce(d Device, req relayproto.PushRequest) (relayResult, int, error) {
	if p.privateOnly {
		return relayResult{}, -1, errRelayOff
	}
	body, _ := json.Marshal(req)
	hr, err := http.NewRequest("POST", d.RelayURL+"/v1/push", bytes.NewReader(body))
	if err != nil {
		return relayResult{}, -1, fmt.Errorf("%w: %v", errNotSent, err) // not a status: a request that cannot be made is not tried again
	}
	hr.Header.Set("Authorization", "Bearer "+d.RelayGrant)
	hr.Header.Set("Content-Type", "application/json")
	sent := time.Now()
	resp, err := p.relay.Do(hr)
	if err != nil {
		return relayResult{}, 0, err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096)) // read to the end, so an HTTP/1 connection is reused
		_ = resp.Body.Close()
	}()
	var out struct {
		Error  string `json:"error"`
		Reason string `json:"reason"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&out)
	switch {
	case resp.StatusCode == 200:
		if req.Type != "liveactivity" { // when the relay (and APNs behind it) took it: wake-up latency (docs/assistant/assistant.md)
			p.logf("relay %s: %s push accepted in %d ms", d.Name, req.Type, time.Since(sent).Milliseconds())
		}
		return relayResult{}, 200, nil
	case resp.StatusCode == http.StatusGone:
		p.logf("relay %s: %s token gone (%s)", d.Name, req.Type, out.Reason)
		return relayResult{gone: true}, resp.StatusCode, nil
	default:
		return relayResult{}, resp.StatusCode, &relayRefusal{status: resp.StatusCode, msg: out.Error, reason: out.Reason}
	}
}

// unstoredGrant is a grant the relay gave and the database did not take: good for the push at hand, not kept.
type unstoredGrant struct {
	error
	grant string
}

func (e *unstoredGrant) Unwrap() error { return e.error }

// renewGrant registers the device's token with its relay again and keeps the new grant.
func (p *Pusher) renewGrant(d Device) (Device, error) {
	if p.privateOnly {
		return d, errRelayOff
	}
	var req relayproto.RegisterRequest
	switch d.PushService {
	case relayproto.ServiceFCM:
		if d.PushToken == "" || d.Topic == "" {
			return d, fmt.Errorf("device has no token to register")
		}
		req = relayproto.RegisterRequest{Service: relayproto.ServiceFCM, FCMToken: d.PushToken, Topic: d.Topic}
	default:
		if d.APNSToken == "" || d.Topic == "" {
			return d, fmt.Errorf("device has no token to register")
		}
		env := d.APNSEnv
		if env != "sandbox" {
			env = "production"
		}
		req = relayproto.RegisterRequest{APNSToken: d.APNSToken, Env: env, Topic: d.Topic}
	}
	body, _ := json.Marshal(req)
	resp, err := p.relay.Post(d.RelayURL+"/v1/register", "application/json", bytes.NewReader(body))
	if err != nil {
		return d, err
	}
	defer resp.Body.Close()
	var out struct {
		Grant string `json:"grant"`
		Error string `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&out)
	if resp.StatusCode != 200 || out.Grant == "" {
		return d, fmt.Errorf("register: %d %s", resp.StatusCode, out.Error)
	}
	p.saveMu.Lock()
	defer p.saveMu.Unlock()
	p.mu.Lock()
	cur, ok := p.devices[d.DeviceID]
	kept := ok && samePushTarget(cur, d)
	p.mu.Unlock()
	if !kept {
		return d, fmt.Errorf("push registration changed during grant renewal")
	}
	previous := cur.RelayGrant
	cur.RelayGrant = out.Grant
	if err := p.writeDevice(cur); errors.Is(err, db.ErrPushRegistrationConflict) {
		return d, err
	} else if err != nil {
		return d, &unstoredGrant{error: err, grant: out.Grant}
	}
	p.mu.Lock()
	if previous != out.Grant {
		p.replaced[d.DeviceID] = previous
	}
	if latest := p.devices[d.DeviceID]; latest.LastPushAt.After(cur.LastPushAt) {
		cur.LastPushAt = latest.LastPushAt
	}
	p.devices[d.DeviceID] = cur
	p.mu.Unlock()
	p.logf("relay %s: grant renewed", d.Name)
	d.RelayGrant = out.Grant
	return d, nil
}

// postUnifiedPushLogged posts an HPKE-sealed payload directly to a device's UnifiedPush distributor endpoint,
// retrying transient network / 429 / 5xx failures and treating 404 / 410 as a gone endpoint.
func (p *Pusher) postUnifiedPushLogged(d Device, pushType, priority, topic string, sealed []byte, waits []time.Duration, budget time.Duration, log pushapp.CardLog) (res relayResult, err error) {
	p.sendMu.RLock()
	defer p.sendMu.RUnlock()
	if !p.currentPushTarget(d) {
		log.Record("unifiedpush", "failed", "registration_changed")
		return res, errRegistrationChanged
	}
	defer func() {
		if !res.gone && !errors.Is(err, errRegistrationChanged) {
			p.pushedAs(d, pushType, err)
		}
	}()
	var status int
	var first error
	tries, changed := pushapp.Retry(waits, budget, p.now(), p.now, p.sleepFor, func() bool { return p.currentPushTarget(d) }, func() bool {
		res, status, err = p.postUnifiedPushOnce(d, pushType, priority, topic, sealed)
		log.Response("unifiedpush", status)
		if first == nil {
			first = err
		}
		return err != nil && relayRetryable(status)
	})
	if changed {
		log.Record("unifiedpush", "failed", "registration_changed")
		return relayResult{}, errRegistrationChanged
	}
	switch {
	case tries == 1:
	case err == nil:
		p.logf("unifiedpush %s: %s push went through on try %d, after %v", d.Name, pushType, tries, first)
	default:
		err = fmt.Errorf("%w (%d tries)", err, tries)
	}
	return res, err
}

func (p *Pusher) postUnifiedPushOnce(d Device, pushType, priority, topic string, sealed []byte) (relayResult, int, error) {
	if p.privateOnly {
		return relayResult{}, -1, errRelayOff
	}
	if !p.validUnifiedPushEndpoint(d.PushEndpoint) {
		return relayResult{}, -1, fmt.Errorf("%w: invalid unifiedpush endpoint", errNotSent)
	}
	hr, err := http.NewRequest(http.MethodPost, d.PushEndpoint, bytes.NewReader(sealed))
	if err != nil {
		return relayResult{}, -1, fmt.Errorf("%w: %v", errNotSent, err)
	}
	hr.Header.Set("Content-Type", "application/octet-stream")
	if pushType == "background" {
		hr.Header.Set("TTL", "3600")
		hr.Header.Set("Urgency", "normal")
	} else {
		hr.Header.Set("TTL", "86400")
		if priority == "5" {
			hr.Header.Set("Urgency", "normal")
		} else {
			hr.Header.Set("Urgency", "high")
		}
	}
	if topic != "" {
		hr.Header.Set("Topic", topic)
	}
	client := p.unifiedPush
	if client == nil {
		client = newUnifiedPushClient()
	}
	sent := time.Now()
	resp, err := client.Do(hr)
	if err != nil {
		return relayResult{}, 0, err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		p.logf("unifiedpush %s: %s push accepted in %d ms", d.Name, pushType, time.Since(sent).Milliseconds())
		return relayResult{}, resp.StatusCode, nil
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		p.logf("unifiedpush %s: %s endpoint gone (%d)", d.Name, pushType, resp.StatusCode)
		return relayResult{gone: true}, resp.StatusCode, nil
	default:
		return relayResult{}, resp.StatusCode, &relayRefusal{status: resp.StatusCode, msg: "unifiedpush"}
	}
}

// sealForBytes seals a push's payload to the device's key, stamped with when it was sealed (the phone shows only
// "New messages" for one older than a day, so a replayed old one tells nothing new). Texts too long for one push (an
// ask_user question, a long command) are shortened until it fits: the full text is in the app.
func (p *Pusher) sealForBytes(d Device, payload map[string]any) ([]byte, error) {
	pub, err := pushcrypto.PublicKey(d.PushKey)
	if err != nil {
		return nil, err
	}
	stamped := make(map[string]any, len(payload)+1)
	for k, v := range payload {
		stamped[k] = v
	}
	stamped["iat"] = p.now().Unix()
	plain, err := fitAlert(stamped, relayMaxPlain)
	if err != nil {
		return nil, err
	}
	return pushcrypto.Seal(pub, plain)
}

func (p *Pusher) sealFor(d Device, payload map[string]any) (string, error) {
	sealed, err := p.sealForBytes(d, payload)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(sealed), nil
}

// relayMaxPlain is the most JSON one sealed push carries (bytes): what seals to relayproto.MaxSealed base64 characters.
const relayMaxPlain = relayproto.MaxSealed/4*3 - pushcrypto.MinSealed

// relayCollapseID: the relay sees a hash of the collapse id (a card's, cardCollapseID, or another push's), not the id.
func relayCollapseID(id string) string {
	if id == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:16])
}

func fitAlert(payload map[string]any, most int) ([]byte, error) {
	return pushburst.FitAlert(payload, most)
}
