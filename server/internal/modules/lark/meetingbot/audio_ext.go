package meetingbot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

const (
	audioSampleRateHz       = 16000
	defaultUplinkSampleRate = 24000
	defaultUplinkFrameMs    = 20
	audioRetryBaseDelay     = 2 * time.Second
	audioRetryMaxDelay      = 10 * time.Second
	audioStopGraceTimeout   = 3 * time.Second
	audioWriteTimeout       = 5 * time.Second
)

var (
	errCaptureFeedTerminal = errors.New("capture feed terminated")
	errUplinkUnsupported   = errors.New("meeting_audio extension does not support protocol 2 uplink")
	errUplinkClosed        = errors.New("meeting_audio uplink is closed")
)

type uplinkUtteranceState struct {
	text    string
	started bool
	startAt float64
}

// audioUplink owns protocol 2 manager -> extension speaking writes and maps extension speaking_start /
// speaking_end notifications onto CaptureFeed.Speaking spans for echo suppression and minutes attribution.
type audioUplink struct {
	conn          meetingAudioConn
	writeMu       *sync.Mutex
	feed          recordingwire.CaptureFeed
	protocol      int
	uplinkRate    int
	uplinkFrameMs int

	mu             sync.Mutex
	closed         bool
	utterances     map[string]*uplinkUtteranceState
	activeSpeaking string
}

func newAudioUplink(conn meetingAudioConn, writeMu *sync.Mutex, feed recordingwire.CaptureFeed, ready extwire.MeetingAudioFrame) *audioUplink {
	proto := ready.Protocol
	if proto <= 0 {
		proto = extwire.MeetingAudioProtocol
	}
	rate := ready.UplinkSampleRate
	if rate <= 0 {
		rate = defaultUplinkSampleRate
	}
	frameMs := ready.UplinkFrameMs
	if frameMs <= 0 {
		frameMs = defaultUplinkFrameMs
	}
	return &audioUplink{
		conn:          conn,
		writeMu:       writeMu,
		feed:          feed,
		protocol:      proto,
		uplinkRate:    rate,
		uplinkFrameMs: frameMs,
		utterances:    map[string]*uplinkUtteranceState{},
	}
}

func (u *audioUplink) SupportsSpeak() bool {
	return u != nil && u.protocol >= extwire.MeetingAudioProtocolV2
}

func (u *audioUplink) UplinkSampleRate() int {
	if u == nil || u.uplinkRate <= 0 {
		return defaultUplinkSampleRate
	}
	return u.uplinkRate
}

func (u *audioUplink) writeFrame(ctx context.Context, f extwire.MeetingAudioFrame) error {
	if !u.SupportsSpeak() {
		return errUplinkUnsupported
	}
	u.mu.Lock()
	closed := u.closed
	u.mu.Unlock()
	if closed {
		return errUplinkClosed
	}
	raw, err := json.Marshal(f)
	if err != nil {
		return err
	}
	u.writeMu.Lock()
	defer u.writeMu.Unlock()
	return u.conn.WriteText(ctx, raw)
}

func (u *audioUplink) SpeakStart(ctx context.Context, utteranceID string, sampleRate int, initialText string) error {
	if !u.SupportsSpeak() {
		return errUplinkUnsupported
	}
	if sampleRate <= 0 {
		sampleRate = u.UplinkSampleRate()
	}
	u.mu.Lock()
	if u.closed {
		u.mu.Unlock()
		return errUplinkClosed
	}
	st := &uplinkUtteranceState{text: strings.TrimSpace(initialText)}
	u.utterances[utteranceID] = st
	u.mu.Unlock()
	if err := u.writeFrame(ctx, extwire.MeetingAudioFrame{
		Type:        extwire.MAFSpeakStart,
		UtteranceID: extwire.MeetingAudioUtteranceID(utteranceID),
		SampleRate:  sampleRate,
	}); err != nil {
		u.mu.Lock()
		if cur, ok := u.utterances[utteranceID]; ok && cur == st && !cur.started {
			delete(u.utterances, utteranceID)
		}
		u.mu.Unlock()
		return err
	}
	return nil
}

func (u *audioUplink) WriteAudio(ctx context.Context, pcm []byte) error {
	if !u.SupportsSpeak() {
		return errUplinkUnsupported
	}
	if len(pcm) == 0 {
		return nil
	}
	u.mu.Lock()
	closed := u.closed
	u.mu.Unlock()
	if closed {
		return errUplinkClosed
	}
	u.writeMu.Lock()
	defer u.writeMu.Unlock()
	return u.conn.WriteBinary(ctx, pcm)
}

func (u *audioUplink) UpdateText(utteranceID, text string) {
	if u == nil || utteranceID == "" {
		return
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return
	}
	u.mu.Lock()
	if st, ok := u.utterances[utteranceID]; ok {
		st.text = trimmed
	}
	u.mu.Unlock()
}

func (u *audioUplink) SpeakEnd(ctx context.Context, utteranceID, finalText string) error {
	if !u.SupportsSpeak() {
		return errUplinkUnsupported
	}
	u.UpdateText(utteranceID, finalText)
	return u.writeFrame(ctx, extwire.MeetingAudioFrame{
		Type:        extwire.MAFSpeakEnd,
		UtteranceID: extwire.MeetingAudioUtteranceID(utteranceID),
	})
}

func (u *audioUplink) Clear(ctx context.Context, utteranceID string, reason extwire.MeetingAudioClearReason) error {
	if !u.SupportsSpeak() {
		return errUplinkUnsupported
	}
	return u.writeFrame(ctx, extwire.MeetingAudioFrame{
		Type:        extwire.MAFClear,
		UtteranceID: extwire.MeetingAudioUtteranceID(utteranceID),
		Reason:      reason,
	})
}

func (u *audioUplink) onSpeakingStart(utteranceID string, at float64) error {
	if u == nil || u.feed == nil || utteranceID == "" {
		return nil
	}
	u.mu.Lock()
	var (
		prevActive  bool
		prevStartAt float64
		prevText    string
	)
	if prev := u.activeSpeaking; prev != "" && prev != utteranceID {
		prevActive = true
		if pst := u.utterances[prev]; pst != nil {
			prevStartAt = pst.startAt
			prevText = pst.text
		}
		delete(u.utterances, prev)
	}
	st, ok := u.utterances[utteranceID]
	if !ok {
		st = &uplinkUtteranceState{}
		u.utterances[utteranceID] = st
	}
	st.started = true
	st.startAt = at
	text := st.text
	u.activeSpeaking = utteranceID
	u.mu.Unlock()
	if prevActive {
		endAt := at
		if endAt < prevStartAt {
			endAt = prevStartAt
		}
		if err := u.feed.Speaking(false, endAt, prevText); err != nil {
			u.mu.Lock()
			if u.activeSpeaking == utteranceID {
				u.activeSpeaking = ""
			}
			delete(u.utterances, utteranceID)
			u.mu.Unlock()
			return err
		}
	}
	if err := u.feed.Speaking(true, at, text); err != nil {
		u.mu.Lock()
		if u.activeSpeaking == utteranceID {
			u.activeSpeaking = ""
		}
		delete(u.utterances, utteranceID)
		u.mu.Unlock()
		return err
	}
	return nil
}

func (u *audioUplink) onSpeakingEnd(utteranceID string, at float64, durationMs int) error {
	if u == nil || u.feed == nil || utteranceID == "" {
		return nil
	}
	u.mu.Lock()
	st := u.utterances[utteranceID]
	delete(u.utterances, utteranceID)
	wasActive := u.activeSpeaking == utteranceID
	if !wasActive {
		u.mu.Unlock()
		return nil
	}
	u.activeSpeaking = ""
	var startAt float64
	var text string
	if st != nil {
		startAt = st.startAt
		text = st.text
	}
	u.mu.Unlock()
	endAt := at
	if durationMs > 0 {
		if byDur := startAt + float64(durationMs)/1000.0; byDur > endAt {
			endAt = byDur
		}
	}
	if endAt < startAt {
		endAt = startAt
	}
	return u.feed.Speaking(false, endAt, text)
}

func (u *audioUplink) close(at float64) {
	if u == nil {
		return
	}
	u.mu.Lock()
	u.closed = true
	active := u.activeSpeaking
	u.activeSpeaking = ""
	var text string
	var startAt float64
	if active != "" {
		if st := u.utterances[active]; st != nil {
			text = st.text
			startAt = st.startAt
		}
	}
	clear(u.utterances)
	u.mu.Unlock()
	if active != "" && u.feed != nil {
		if at < startAt {
			at = startAt
		}
		_ = u.feed.Speaking(false, at, text)
	}
}

func isFeedDone(feed recordingwire.CaptureFeed) bool {
	if feed == nil {
		return true
	}
	ch := feed.Done()
	if ch == nil {
		return false
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func isTerminalFeedError(err error, feed recordingwire.CaptureFeed) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, recordingwire.ErrRecordingStopped) || errors.Is(err, recordingwire.ErrFeedClosed) {
		return true
	}
	var feedErr *recordingwire.CaptureFeedError
	if errors.As(err, &feedErr) {
		return true
	}
	return isFeedDone(feed)
}

// runAudioStream connects to the installed meeting_audio extension for kind "lark" and forwards decoded
// 16 kHz mono PCM16LE audio frames and seek markers directly into feed until ctx is canceled or feed terminates.
func (sess *session) runAudioStream(ctx context.Context, feed recordingwire.CaptureFeed) {
	if sess == nil || sess.svc == nil || sess.svc.host == nil || feed == nil {
		return
	}
	if !sess.svc.host.HasMeetingAudio(string(recordingwire.CaptureKindLark)) {
		return
	}

	sess.mu.Lock()
	meetingID := sess.meetingID
	recordingID := sess.recordingID
	sess.mu.Unlock()

	backoff := sess.svc.audioRetryDelay()
	if backoff <= 0 {
		backoff = audioRetryBaseDelay
	}
	delay := backoff
	var firstAudioAnchored atomic.Bool
	feedDone := feed.Done()

	for ctx.Err() == nil && !isFeedDone(feed) {
		err := sess.runAudioAttempt(ctx, feed, meetingID, recordingID, &firstAudioAnchored)
		if ctx.Err() != nil || isFeedDone(feed) || errors.Is(err, errCaptureFeedTerminal) {
			return
		}
		if err != nil {
			sess.svc.logf("meetingbot: meeting_audio stream ended recording=%s: %v", recordingID, err)
		}
		if !sess.svc.host.HasMeetingAudio(string(recordingwire.CaptureKindLark)) {
			sess.svc.logf("meetingbot: meeting_audio provider no longer available recording=%s; stopping audio stream", recordingID)
			return
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-feedDone:
			timer.Stop()
			return
		case <-timer.C:
		}
		delay *= 2
		if delay > audioRetryMaxDelay {
			delay = audioRetryMaxDelay
		}
	}
}

func (sess *session) runAudioAttempt(
	ctx context.Context,
	feed recordingwire.CaptureFeed,
	meetingID, recordingID string,
	firstAudioAnchored *atomic.Bool,
) error {
	dialCtx, cancelDial := context.WithTimeout(ctx, meetingCallTimeout)
	conn, err := sess.svc.host.DialMeetingAudio(dialCtx, string(recordingwire.CaptureKindLark))
	cancelDial()
	if err != nil {
		return err
	}
	defer conn.Close()

	var writeMu sync.Mutex
	writeFrame := func(wctx context.Context, f extwire.MeetingAudioFrame) error {
		raw, err := json.Marshal(f)
		if err != nil {
			return err
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		return conn.WriteText(wctx, raw)
	}

	startCtx, cancelStart := context.WithTimeout(ctx, audioWriteTimeout)
	err = writeFrame(startCtx, extwire.MeetingAudioFrame{
		Type:        extwire.MAFStart,
		Protocol:    extwire.MeetingAudioProtocol,
		MaxProtocol: extwire.MeetingAudioProtocolV2,
		Kind:        extwire.MeetingAudioKind(recordingwire.CaptureKindLark),
		MeetingID:   extwire.MeetingAudioMeetingID(meetingID),
		RecordingID: extwire.MeetingAudioRecordingID(recordingID),
		SampleRate:  audioSampleRateHz,
	})
	cancelStart()
	if err != nil {
		return err
	}

	var uplink *audioUplink
	defer func() {
		if uplink != nil {
			uplink.close(sess.audioPositionSec())
			sess.clearAudioUplink(uplink)
		}
	}()

	feedDone := feed.Done()
	readDone := make(chan struct{})
	closerDone := make(chan struct{})
	go func() {
		defer close(closerDone)
		select {
		case <-ctx.Done():
		case <-feedDone:
		case <-readDone:
			return
		}
		stopCtx, cancelStop := context.WithTimeout(context.Background(), audioStopGraceTimeout)
		_ = writeFrame(stopCtx, extwire.MeetingAudioFrame{Type: extwire.MAFStop})
		cancelStop()
		timer := time.NewTimer(audioStopGraceTimeout)
		select {
		case <-readDone:
			timer.Stop()
		case <-timer.C:
			_ = conn.Close()
		}
	}()
	defer func() {
		close(readDone)
		_ = conn.Close()
		<-closerDone
	}()

	for {
		isBinary, data, err := conn.Read(context.Background())
		if err != nil {
			if ctx.Err() != nil || isFeedDone(feed) {
				return nil
			}
			return err
		}
		if isBinary {
			if len(data) == 0 {
				continue
			}
			if firstAudioAnchored.CompareAndSwap(false, true) {
				now := sess.svc.clock().UTC()
				sess.mu.Lock()
				if sess.clock != nil {
					sess.clock.SetAudioAnchor(now)
				}
				sess.mu.Unlock()
			}
			if err := feed.Audio(data); err != nil {
				if errors.Is(err, recordingwire.ErrRecordingStopped) {
					sess.requestEnd("recording_stopped")
					return errCaptureFeedTerminal
				}
				if isTerminalFeedError(err, feed) {
					if !errors.Is(err, recordingwire.ErrFeedClosed) {
						sess.svc.logf("meetingbot: capture feed rejected audio recording=%s: %v", recordingID, err)
					}
					return errCaptureFeedTerminal
				}
				return err
			}
			sess.advanceAudioSamples(len(data))
			sess.noteAudioReceived()
			if tap := sess.audioTap(); tap != nil {
				tap(data)
			}
			continue
		}

		var frame extwire.MeetingAudioFrame
		if err := json.Unmarshal(data, &frame); err != nil {
			sess.svc.logf("meetingbot: ignoring invalid meeting_audio frame recording=%s: %v", recordingID, err)
			continue
		}
		switch frame.Type {
		case extwire.MAFReady:
			if uplink == nil {
				uplink = newAudioUplink(conn, &writeMu, feed, frame)
				sess.setAudioUplink(uplink)
			}
		case extwire.MAFSpeakingStart:
			if uplink != nil {
				if err := uplink.onSpeakingStart(string(frame.UtteranceID), sess.audioPositionSec()); err != nil {
					if errors.Is(err, recordingwire.ErrRecordingStopped) {
						sess.requestEnd("recording_stopped")
						return errCaptureFeedTerminal
					}
					if isTerminalFeedError(err, feed) {
						return errCaptureFeedTerminal
					}
				}
			}
		case extwire.MAFSpeakingEnd:
			if uplink != nil {
				if err := uplink.onSpeakingEnd(string(frame.UtteranceID), sess.audioPositionSec(), frame.DurationMs); err != nil {
					if errors.Is(err, recordingwire.ErrRecordingStopped) {
						sess.requestEnd("recording_stopped")
						return errCaptureFeedTerminal
					}
					if isTerminalFeedError(err, feed) {
						return errCaptureFeedTerminal
					}
				}
			}
		case extwire.MAFGetEndpoint:
			resp := extwire.MeetingAudioFrame{
				Type:      extwire.MAFEndpoint,
				RequestID: frame.RequestID,
			}
			fetchCtx, cancelFetch := context.WithTimeout(ctx, meetingCallTimeout)
			ep, fetchErr := sess.client.RealtimeEndpoint(fetchCtx, meetingID)
			cancelFetch()
			if fetchErr != nil || strings.TrimSpace(ep.WebSocketURL()) == "" {
				// Never log raw URLs, query strings, tokens, response bodies, or raw error text; log only
				// the sanitized failure category, numeric error code / HTTP status, and key names on empty_url.
				sess.svc.logf("meetingbot: fetch realtime endpoint failed meeting_id=%s recording=%s%s",
					meetingID, recordingID, formatRealtimeEndpointFailure(ep, fetchErr))
				resp.Code = extwire.MACodeEndpointUnavailable
			} else {
				resp.URL = ep.WebSocketURL()
			}
			wctx, cancelW := context.WithTimeout(context.Background(), audioWriteTimeout)
			werr := writeFrame(wctx, resp)
			cancelW()
			if werr != nil {
				return werr
			}
		case extwire.MAFSeek:
			if frame.At != nil {
				if err := feed.Seek(*frame.At); err != nil {
					if errors.Is(err, recordingwire.ErrRecordingStopped) {
						sess.requestEnd("recording_stopped")
						return errCaptureFeedTerminal
					}
					if isTerminalFeedError(err, feed) {
						if !errors.Is(err, recordingwire.ErrFeedClosed) {
							sess.svc.logf("meetingbot: capture feed rejected seek recording=%s: %v", recordingID, err)
						}
						return errCaptureFeedTerminal
					}
					return err
				}
				sess.seekAudioPosition(*frame.At)
			}
		case extwire.MAFWarning:
			sess.svc.logf("meetingbot: meeting_audio warning recording=%s code=%s: %s", recordingID, frame.Code, frame.Message)
		case extwire.MAFError:
			sess.svc.logf("meetingbot: meeting_audio error recording=%s code=%s fatal=%v: %s", recordingID, frame.Code, frame.Fatal, frame.Message)
			if frame.Fatal {
				return errors.New("meeting_audio fatal error: " + string(frame.Code))
			}
		case extwire.MAFDone:
			return nil
		}
	}
}

type httpStatusCoder interface {
	HTTPStatus() int
}

type responseKeyLister interface {
	ResponseKeys() []string
}

type realtimeEndpointFailure struct {
	category   string
	apiCode    int
	httpStatus int
	keys       []string
}

// classifyRealtimeEndpointFailure turns a RealtimeEndpoint error (or empty URL) into strictly sanitized
// diagnostic fields (category, numeric code, numeric HTTP status, and top-level JSON key names). It never
// extracts error messages, URLs, query parameters, tokens, or JSON values.
func classifyRealtimeEndpointFailure(ep larkmeetingwire.RealtimeEndpoint, err error) realtimeEndpointFailure {
	if err == nil {
		if strings.TrimSpace(ep.WebSocketURL()) == "" {
			return realtimeEndpointFailure{category: "empty_url"}
		}
		return realtimeEndpointFailure{category: "unknown"}
	}
	var keyErr responseKeyLister
	if errors.As(err, &keyErr) {
		return realtimeEndpointFailure{category: "empty_url", keys: sanitizeDiagnosticKeys(keyErr.ResponseKeys())}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return realtimeEndpointFailure{category: "timeout"}
	}
	if errors.Is(err, context.Canceled) {
		return realtimeEndpointFailure{category: "canceled"}
	}
	var apiErr *botcard.APIError
	if errors.As(err, &apiErr) {
		return realtimeEndpointFailure{
			category: classifyFeishuAPICode(apiErr.Code),
			apiCode:  apiErr.Code,
		}
	}
	var statusErr httpStatusCoder
	if errors.As(err, &statusErr) {
		status := statusErr.HTTPStatus()
		var syntaxErr *json.SyntaxError
		var typeErr *json.UnmarshalTypeError
		cat := "http_error"
		switch {
		case status == http.StatusTooManyRequests:
			cat = "rate_limited"
		case status == http.StatusUnauthorized:
			cat = "token_invalid"
		case status == http.StatusForbidden:
			cat = "permission_denied"
		case errors.As(err, &syntaxErr) || errors.As(err, &typeErr):
			cat = "decode"
		}
		return realtimeEndpointFailure{category: cat, httpStatus: status}
	}
	var syntaxErr *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &syntaxErr) || errors.As(err, &typeErr) {
		return realtimeEndpointFailure{category: "decode"}
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		if netErr.Timeout() {
			return realtimeEndpointFailure{category: "timeout"}
		}
		return realtimeEndpointFailure{category: "network"}
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return realtimeEndpointFailure{category: "network"}
	}
	if code := botcard.ErrorCode(err); code != 0 {
		return realtimeEndpointFailure{category: classifyFeishuAPICode(code), apiCode: code}
	}
	return realtimeEndpointFailure{category: "unknown"}
}

func classifyFeishuAPICode(code int) string {
	switch {
	case botcard.TokenGone(code):
		return "token_invalid"
	case code == 99991672 || code == 99991676 || code == 99991679 || code == 99991401:
		return "permission_denied"
	case code == 99991400 || code == 230429:
		return "rate_limited"
	case code == 121005 || code == 131006 || code == 121104 || code == 20001:
		return "meeting_state"
	default:
		return "api_error"
	}
}

func sanitizeDiagnosticKeys(keys []string) []string {
	if len(keys) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(keys), 12))
	for _, k := range keys {
		if len(k) == 0 || len(k) > 48 {
			continue
		}
		ok := true
		for i := 0; i < len(k); i++ {
			ch := k[i]
			if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' || ch == '-' || ch == '.') {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, k)
			if len(out) == 12 {
				break
			}
		}
	}
	return out
}

func formatRealtimeEndpointFailure(ep larkmeetingwire.RealtimeEndpoint, err error) string {
	f := classifyRealtimeEndpointFailure(ep, err)
	var b strings.Builder
	b.WriteString(" category=")
	b.WriteString(f.category)
	if f.apiCode != 0 {
		fmt.Fprintf(&b, " code=%d", f.apiCode)
	}
	if f.httpStatus != 0 {
		fmt.Fprintf(&b, " http_status=%d", f.httpStatus)
	}
	if len(f.keys) > 0 {
		b.WriteString(" keys=")
		b.WriteString(strings.Join(f.keys, ","))
	}
	return b.String()
}
