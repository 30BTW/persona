package bot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/extensions/lark/formats"
)

var errNoOwner = ext.CannotSend("the bot has no paired owner yet")

type plannedSegment struct {
	kind    string // card | text | image | file
	uuid    string
	msgType string
	content string // known for text/card; empty for media until uploaded
	blob    *wire.ChannelBlob
}

// planSegments fixes the deterministic order and per-segment uuid before any platform call. The index
// and type make the uuid stable across retries and distinct for text, images and files. A card or content
// encoding failure is returned before any receipt is occupied or platform request is made.
func (s *Service) planSegments(p wire.ChannelSendParams) ([]plannedSegment, error) {
	var segs []plannedSegment
	add := func(kind, msgType, content string, blob *wire.ChannelBlob) {
		uuid := formats.FeishuHashedKey("cs", p.Ref, strconv.Itoa(len(segs)), kind)
		segs = append(segs, plannedSegment{kind: kind, uuid: uuid, msgType: msgType, content: content, blob: blob})
	}
	if p.Ask != nil {
		card, err := s.cfg.renderCard(p.Text, p.Ask)
		if err != nil {
			return nil, err
		}
		add("card", "interactive", card, nil)
	} else if strings.TrimSpace(p.Text) != "" {
		b, err := json.Marshal(map[string]string{"text": p.Text})
		if err != nil {
			return nil, err
		}
		add("text", "text", string(b), nil)
	}
	for i := range p.Images {
		blob := p.Images[i]
		if strings.HasPrefix(strings.ToLower(blob.Mime), "image/") {
			add("image", "image", "", &blob)
		} else {
			add("file", "file", "", &blob)
		}
	}
	return segs, nil
}

func newSegmentDocs(plans []plannedSegment) []segmentDoc {
	segs := make([]segmentDoc, len(plans))
	for i, pl := range plans {
		segs[i] = segmentDoc{Index: i, Kind: pl.kind, UUID: pl.uuid, State: segPending}
	}
	return segs
}

// send is the channel.send implementation. In-process singleflight plus the durable per-segment receipt
// guarantee each segment is actually sent at most once, including concurrent calls and restart.
func (s *Service) send(ctx context.Context, p wire.ChannelSendParams) (wire.ChannelSendResult, error) {
	if strings.TrimSpace(p.Ref) == "" {
		// The host requires a non-empty ref; reject before deriving the receipt key or touching storage.
		return wire.ChannelSendResult{}, &ext.Error{Code: "invalid_params", Message: "channel.send requires a ref"}
	}
	key := receiptKeyOf(p.Ref)

	s.sendMu.Lock()
	if call, ok := s.inflight[key]; ok {
		s.sendMu.Unlock()
		select {
		case <-call.done:
			return call.result, call.err
		case <-ctx.Done():
			return wire.ChannelSendResult{}, ctx.Err()
		}
	}
	call := &sendCall{done: make(chan struct{})}
	s.inflight[key] = call
	s.sendMu.Unlock()

	defer func() {
		s.sendMu.Lock()
		delete(s.inflight, key)
		s.sendMu.Unlock()
		close(call.done)
	}()

	call.result, call.err = s.sendOnce(ctx, p, key)
	return call.result, call.err
}

func (s *Service) sendOnce(ctx context.Context, p wire.ChannelSendParams, key string) (wire.ChannelSendResult, error) {
	// Plan and encode before touching storage or the platform: an encoding failure leaves no receipt.
	plans, err := s.planSegments(p)
	if err != nil {
		return wire.ChannelSendResult{}, err
	}
	if len(plans) == 0 {
		return wire.ChannelSendResult{}, errors.New("channel.send carried nothing to send")
	}
	fp, err := fingerprintOf(p)
	if err != nil {
		return wire.ChannelSendResult{}, err
	}

	doc, rev, found, err := s.loadReceipt(ctx, key)
	if err != nil {
		return wire.ChannelSendResult{}, err
	}
	var segs []segmentDoc
	if found {
		if doc.Fingerprint != fp {
			return wire.ChannelSendResult{}, errFingerprintConflict
		}
		if len(doc.Segments) != len(plans) {
			return wire.ChannelSendResult{}, errors.New("send receipt segment plan differs from payload")
		}
		segs = doc.Segments
		for _, seg := range segs {
			switch seg.State {
			case segUnknown, segSending:
				// sending is persisted immediately before dispatch, so it may have reached the platform;
				// never resume it. pending means the claim was stored but the request was never sent.
				return wire.ChannelSendResult{}, errors.New("send segment outcome unknown; not resending")
			}
		}
	} else {
		segs = newSegmentDocs(plans)
		doc = &receiptDoc{Ref: p.Ref, Fingerprint: fp, State: segSending, Segments: segs, At: s.cfg.now()}
		if err := s.putReceipt(ctx, key, 0, doc); err != nil {
			return wire.ChannelSendResult{}, err
		}
		rev = 1 // the claim is revision 1
	}

	primaryID := ""
	allSent := true
	for _, seg := range segs {
		if seg.State != segSent {
			allSent = false
		} else if primaryID == "" {
			primaryID = seg.MessageID
		}
	}
	if allSent {
		// Completed replay: return the stored id without any platform call, including thread lookup.
		return wire.ChannelSendResult{MessageID: primaryID}, nil
	}

	replyInThread := false
	if p.ReplyTo != "" {
		threadID, terr := s.api().messageThread(ctx, p.ReplyTo)
		if terr != nil {
			return wire.ChannelSendResult{}, terr
		}
		replyInThread = threadID != ""
	}

	persist := func() error {
		doc.Segments = segs
		doc.At = s.cfg.now()
		if err := s.putReceipt(ctx, key, rev, doc); err != nil {
			return err
		}
		rev++
		return nil
	}

	// The owner is required for proactive sends; reply anchors need no owner id.
	if p.ReplyTo == "" && s.cfg.identity.OwnerOpenID() == "" {
		s.markAllFailed(doc, segs)
		doc.State = segFailed
		_ = persist()
		return wire.ChannelSendResult{}, errNoOwner
	}

	// Phase 1: upload every media segment before sending the first message, so a later upload failure
	// cannot leave a partially sent message batch without a known upload set.
	for i, pl := range plans {
		if pl.blob == nil || segs[i].UploadKey != "" {
			continue
		}
		key, err := s.api().uploadBlob(ctx, pl)
		if err != nil {
			// No message segment has been dispatched in the upload phase, so every unsent segment is safe to retry.
			s.markAllFailed(doc, segs)
			_ = persist()
			return wire.ChannelSendResult{}, err
		}
		segs[i].UploadKey = key
		if err := persist(); err != nil {
			return wire.ChannelSendResult{}, err
		}
	}

	// Phase 2: send segments in order; earlier sent segments are never repeated.
	for i, pl := range plans {
		if segs[i].State == segSent {
			if primaryID == "" {
				primaryID = segs[i].MessageID
			}
			continue
		}
		if err := ctx.Err(); err != nil {
			s.markFromFailed(doc, segs, i)
			_ = persist()
			return wire.ChannelSendResult{}, errors.Join(errDefiniteNotSent, err)
		}
		segs[i].State = segSending
		if err := persist(); err != nil {
			return wire.ChannelSendResult{}, err
		}

		content := pl.content
		if pl.blob != nil {
			if pl.kind == "image" {
				b, _ := json.Marshal(map[string]string{"image_key": segs[i].UploadKey})
				content = string(b)
			} else {
				b, _ := json.Marshal(map[string]string{"file_key": segs[i].UploadKey})
				content = string(b)
			}
		}

		mid, err := s.dispatchSegment(ctx, p, pl, content, replyInThread)
		if err != nil {
			state, reason := classifySendError(err)
			segs[i].State = state
			doc.State = state
			if state == segFailed {
				// Later segments were not sent; mark them retryable. An unknown segment already blocks them.
				s.markFromFailed(doc, segs, i+1)
			}
			doc.Err = clip(reason, 300)
			_ = persist()
			if pl.kind == "card" && state == segFailed && primaryID == "" {
				// The question card was definitively refused and nothing was sent: the hub asks in text.
				return wire.ChannelSendResult{}, ext.NoButtons(reason)
			}
			return wire.ChannelSendResult{}, err
		}

		segs[i].State = segSent
		segs[i].MessageID = mid
		if primaryID == "" {
			// Receipt and reverse index commit together so a crash cannot leave edit without a kind.
			if err := s.commitReceiptAndIndex(ctx, key, rev, doc, mid); err != nil {
				s.cfg.logf("lark bot: record receipt with index: %v", err)
			} else {
				rev++
			}
			primaryID = mid
		} else if err := persist(); err != nil {
			// The message was sent; a stale claim only blocks a later resend, which is safe.
			s.cfg.logf("lark bot: record segment receipt: %v", err)
		}
	}

	doc.State = segSent
	doc.MessageID = primaryID
	doc.Err = ""
	_ = persist()
	return wire.ChannelSendResult{MessageID: primaryID}, nil
}

func (s *Service) dispatchSegment(ctx context.Context, p wire.ChannelSendParams, pl plannedSegment, content string, inThread bool) (string, error) {
	api := s.api()
	if p.ReplyTo != "" {
		return api.replyMessage(ctx, p.ReplyTo, pl.msgType, content, pl.uuid, inThread)
	}
	owner := s.cfg.identity.OwnerOpenID()
	return api.sendMessage(ctx, "open_id", owner, pl.msgType, content, pl.uuid)
}

// markFromFailed marks index i and every later, not-yet-sent segment failed (definitely not sent).
func (s *Service) markFromFailed(doc *receiptDoc, segs []segmentDoc, from int) {
	for i := from; i < len(segs); i++ {
		if segs[i].State != segSent {
			segs[i].State = segFailed
		}
	}
	doc.State = segFailed
}

func (s *Service) markAllFailed(doc *receiptDoc, segs []segmentDoc) {
	s.markFromFailed(doc, segs, 0)
}

// edit implements channel.edit. Text messages use the message PUT API; cards use the card PATCH API.
func (s *Service) edit(ctx context.Context, p wire.ChannelEditParams) error {
	content, card, err := s.editContent(ctx, p.MessageID, p.Text)
	if err != nil {
		return err
	}
	api := s.api()
	if card {
		return api.updateCardMessage(ctx, p.MessageID, content)
	}
	return api.updateTextMessage(ctx, p.MessageID, content)
}

func (s *Service) editContent(ctx context.Context, messageID, text string) (content string, card bool, err error) {
	kind, found, err := s.segmentKindForMessage(ctx, messageID)
	if err != nil {
		return "", false, err
	}
	if !found {
		// The kind is unknown (older/missing receipt); never guess text and PATCH the wrong API.
		return "", false, errors.New("cannot determine sent message kind for edit")
	}
	if kind == "card" {
		rendered, rerr := renderCard(text, nil)
		if rerr != nil {
			return "", false, rerr
		}
		return rendered, true, nil
	}
	b, _ := json.Marshal(map[string]string{"text": text})
	return string(b), false, nil
}

// ChannelHandler answers the hub's channel namespace calls. It is wired into program.go only when the
// contribution is active (P5); until then the package has no entry point.
func (s *Service) ChannelHandler() ext.Handler {
	return func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case "send":
			var p wire.ChannelSendParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			return s.send(ctx, p)
		case "edit":
			var p wire.ChannelEditParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			return struct{}{}, s.edit(ctx, p)
		default:
			return nil, &ext.Error{Code: "unknown_method", Message: "unknown channel method"}
		}
	}
}

// classifySendError decides whether a message request outcome is unknown (never resend) or a definite
// refusal/not-sent (the same segment may be retried).
func classifySendError(err error) (string, string) {
	if errors.Is(err, errDefiniteNotSent) {
		return segFailed, err.Error()
	}
	var pe *platformError
	if errors.As(err, &pe) {
		switch {
		case pe.status >= 500:
			return segUnknown, pe.Error()
		case pe.code == codeMessageBeingSent:
			return segUnknown, pe.Error()
		case pe.status == http.StatusTooManyRequests || pe.code == 99991400 || pe.code == 230020:
			return segFailed, pe.Error()
		case pe.status >= 400:
			return segFailed, pe.Error()
		}
	}
	return segUnknown, err.Error()
}

type platformError struct {
	status    int
	code      int
	msg       string
	transport bool
}

func (e *platformError) Error() string {
	if e.transport {
		return "lark bot: platform transport error"
	}
	return fmt.Sprintf("lark bot: HTTP %d code %d: %s", e.status, e.code, e.msg)
}

const codeMessageBeingSent = 230049

type feishuAPI struct {
	domain   string
	http     *http.Client
	platform Platform
	now      func() time.Time
}

func (s *Service) api() *feishuAPI {
	return &feishuAPI{domain: s.cfg.domain, http: s.cfg.httpClient, platform: s.cfg.platform, now: s.cfg.now}
}

func (a *feishuAPI) token(ctx context.Context) (string, error) {
	token, _, err := a.platform.TenantToken(ctx)
	if err != nil {
		return "", fmt.Errorf("%w: %v", errDefiniteNotSent, err)
	}
	return token, nil
}

func (a *feishuAPI) do(ctx context.Context, method, path string, query url.Values, body []byte, contentType string) ([]byte, error) {
	token, err := a.token(ctx)
	if err != nil {
		return nil, err
	}
	u := strings.TrimRight(a.domain, "/") + path
	if query != nil {
		u += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return nil, &platformError{transport: true, msg: err.Error()}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, &platformError{transport: true, msg: err.Error()}
	}
	var env struct {
		Code int             `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, &platformError{status: resp.StatusCode, transport: true, msg: "invalid platform response"}
	}
	if resp.StatusCode/100 != 2 || env.Code != 0 {
		return nil, &platformError{status: resp.StatusCode, code: env.Code, msg: clip(env.Msg, 200)}
	}
	return env.Data, nil
}

func (a *feishuAPI) sendMessage(ctx context.Context, idType, receiveID, msgType, content, uuid string) (string, error) {
	in := map[string]string{"receive_id": receiveID, "msg_type": msgType, "content": content, "uuid": uuid}
	body, _ := json.Marshal(in)
	data, err := a.do(ctx, http.MethodPost, "/open-apis/im/v1/messages",
		url.Values{"receive_id_type": {idType}}, body, "application/json; charset=utf-8")
	if err != nil {
		return "", err
	}
	var out struct {
		MessageID string `json:"message_id"`
	}
	if json.Unmarshal(data, &out) != nil || out.MessageID == "" {
		return "", &platformError{status: 200, transport: true, msg: "missing message_id"}
	}
	return out.MessageID, nil
}

func (a *feishuAPI) replyMessage(ctx context.Context, messageID, msgType, content, uuid string, inThread bool) (string, error) {
	in := map[string]any{"msg_type": msgType, "content": content, "reply_in_thread": inThread, "uuid": uuid}
	body, _ := json.Marshal(in)
	path := "/open-apis/im/v1/messages/" + url.PathEscape(messageID) + "/reply"
	data, err := a.do(ctx, http.MethodPost, path, nil, body, "application/json; charset=utf-8")
	if err != nil {
		return "", err
	}
	var out struct {
		MessageID string `json:"message_id"`
	}
	if json.Unmarshal(data, &out) != nil || out.MessageID == "" {
		return "", &platformError{status: 200, transport: true, msg: "missing message_id"}
	}
	return out.MessageID, nil
}

// updateTextMessage edits a text message with the PUT update-message API and its msg_type.
func (a *feishuAPI) updateTextMessage(ctx context.Context, messageID, textContent string) error {
	body, _ := json.Marshal(map[string]string{"msg_type": "text", "content": textContent})
	path := "/open-apis/im/v1/messages/" + url.PathEscape(messageID)
	_, err := a.do(ctx, http.MethodPut, path, nil, body, "application/json; charset=utf-8")
	return err
}

// updateCardMessage replaces an interactive card through the PATCH card-update API.
func (a *feishuAPI) updateCardMessage(ctx context.Context, messageID, cardJSON string) error {
	body, _ := json.Marshal(map[string]string{"content": cardJSON})
	path := "/open-apis/im/v1/messages/" + url.PathEscape(messageID)
	_, err := a.do(ctx, http.MethodPatch, path, nil, body, "application/json; charset=utf-8")
	return err
}

// messageThread returns the thread id of a message, empty outside a topic. It is the platform's
// source of truth for whether a reply must stay in the original topic.
func (a *feishuAPI) messageThread(ctx context.Context, messageID string) (string, error) {
	data, err := a.do(ctx, http.MethodGet, "/open-apis/im/v1/messages/"+url.PathEscape(messageID), nil, nil, "")
	if err != nil {
		return "", err
	}
	var out struct {
		Items []struct {
			ThreadID string `json:"thread_id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return "", err
	}
	if len(out.Items) > 0 {
		return out.Items[0].ThreadID, nil
	}
	return "", nil
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
