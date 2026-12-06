package assistant

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/i18n"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Translation (docs/apple/ios.md "Translation") is the manager's. The app decides what needs translating (its own setting, its
// own language detection) and asks (POST /api/v1/translate, /api/v1/translate/mail, relayed by the hub); the manager
// asks the translation model (purpose "translate": a cheap one is enough) and keeps the answers in memory, so opening
// the same mail again is instant. Mail is translated by reference (the hub reads the message: inbox.mail_body,
// readable), short texts (Feishu messages of chosen chats) in batches.
//
// New mail is translated as it comes in, not when it is opened (2026-11-01): after each mail collection, open mail
// items whose text is in another script than a target some device asked for (Settings › Translation sent to the hub with the
// device's prefs, InboxConfig.Translate) get the translation stored on the item. The list shows the translated subject
// and preview; opening the mail finds the whole translation there (storedMailTranslation).

const (
	translateBatch       = 30    // texts in one request
	translateText        = 2000  // characters of one short text
	translateMailText    = 12000 // characters of a mail body translated
	translateMessageText = 32000 // a complete reply; longer messages are refused, never silently clipped
	translateCacheMax    = 4000
)

type translateCache struct {
	mu sync.Mutex
	m  map[string]string
}

func (c *translateCache) get(k string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.m[k]
	return v, ok
}

func (c *translateCache) put(k, v string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil || len(c.m) >= translateCacheMax {
		c.m = map[string]string{} // crude, but a day's worth of mail fits many times over
	}
	c.m[k] = v
}

func translateKey(parts ...string) string {
	sum := sha1.Sum([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

// translateFingerprint names the translation model now (models_resolve.go): a changed model does not answer from
// the cache.
func (s *Service) translateFingerprint(ctx context.Context) (string, error) {
	return s.models().ModelFingerprint(ctx, models.PurposeTranslate)
}

// translateTexts translates short texts, keeping their order; cached ones are not sent again.
func (s *Service) translateTexts(ctx context.Context, texts []string, target string) ([]string, error) {
	return s.translateTextsLimit(ctx, texts, target, translateText)
}

func (s *Service) translateTextsLimit(ctx context.Context, texts []string, target string, limit int) ([]string, error) {
	lang, ok := assistantwire.TranslateLanguages[target]
	if !ok {
		return nil, i18n.ErrEnglish("inbox-errors.translation_target", i18n.Args{"target": strconv.Quote(target)})
	}
	fingerprint, err := s.translateFingerprint(ctx)
	if err != nil {
		return nil, err
	}
	b := &s.inbox
	out := make([]string, len(texts))
	source := make([]string, len(texts))
	var todo []int
	for i, t := range texts {
		// A reply's leading indentation can be Markdown code, unlike a normalized short text.
		if limit == translateText {
			t = strings.TrimSpace(t)
		}
		source[i] = t
		if strings.TrimSpace(t) == "" {
			continue
		}
		if v, ok := b.translations.get(translateKey("t", strconv.Itoa(limit), fingerprint, target, t)); ok {
			out[i] = v
		} else {
			todo = append(todo, i)
		}
	}
	if len(todo) == 0 {
		return out, nil
	}
	in := make([]string, len(todo))
	total := 0
	for j, i := range todo {
		in[j] = clip(source[i], limit)
		total += len([]rune(in[j]))
	}
	body, _ := json.Marshal(map[string]any{"texts": in})
	var res struct {
		Texts []string `json:"texts"`
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	// A reasoning model spends hidden tokens first (docs/lessons/agents.md): leave plenty.
	if err := s.inboxModelJSON(cctx, models.PurposeTranslate, prompts.RenderTranslateTexts(prompts.Translation{Language: answerLanguage(s.hello(ctx).Locale), Target: lang}), string(body), min(4000+total*3, 32000), &res); err != nil {
		return nil, err
	}
	if len(res.Texts) != len(in) {
		return nil, i18n.ErrEnglish("inbox-errors.translation_count", i18n.Args{"actual": len(res.Texts), "expected": len(in)})
	}
	for j, i := range todo {
		v := res.Texts[j]
		if limit == translateText {
			v = strings.TrimSpace(v)
		}
		out[i] = v
		if strings.TrimSpace(v) != "" {
			b.translations.put(translateKey("t", strconv.Itoa(limit), fingerprint, target, source[i]), v)
		}
	}
	return out, nil
}

// mailTranslation is POST /api/v1/translate/mail's answer.
type mailTranslation struct {
	ModelFingerprint string `json:"model_fingerprint,omitempty"`
	Subject          string `json:"subject"`
	Text             string `json:"text"`
	Clipped          bool   `json:"clipped,omitempty"` // the body was longer than translated
}

// translateMail translates one message's subject and body (the HTML version as readable text when there is no text
// part): the translation the inbox keeps of it when there is one by the same model, else a new one.
func (s *Service) translateMail(ctx context.Context, ref assistantwire.InboxMailRef, target string) (mailTranslation, error) {
	if _, ok := assistantwire.TranslateLanguages[target]; !ok {
		return mailTranslation{}, i18n.ErrEnglish("inbox-errors.translation_target", i18n.Args{"target": strconv.Quote(target)})
	}
	fingerprint, err := s.translateFingerprint(ctx)
	if err != nil {
		return mailTranslation{}, err
	}
	if t, ok := s.storedMailTranslation(ctx, ref, target, fingerprint); ok { // translated when it came in
		return t, nil
	}
	return s.translateMailFresh(ctx, ref, target, fingerprint)
}

// translateMailFresh is translateMail without the inbox's translation (the background pass makes those).
func (s *Service) translateMailFresh(ctx context.Context, ref assistantwire.InboxMailRef, target, fingerprint string) (mailTranslation, error) {
	lang, ok := assistantwire.TranslateLanguages[target]
	if !ok {
		return mailTranslation{}, i18n.ErrEnglish("inbox-errors.translation_target", i18n.Args{"target": strconv.Quote(target)})
	}
	b := &s.inbox
	folder := assistantwire.MailFolderKey(ref.AccountID, ref.Mailbox)
	b.mu.Lock()
	generation := b.mailBaselines[folder+"#e"]
	b.mu.Unlock()
	key := translateKey("m", fingerprint, folder, fmt.Sprint(generation), fmt.Sprint(ref.UID), target)
	if v, ok := b.translations.get(key); ok {
		var t mailTranslation
		if json.Unmarshal([]byte(v), &t) == nil {
			return t, nil
		}
	}
	ref.Readable = true
	m, err := s.inboxMailBody(ctx, ref)
	if err != nil {
		return mailTranslation{}, err
	}
	text := strings.TrimSpace(m.Text)
	var t mailTranslation
	if r := []rune(text); len(r) > translateMailText {
		text, t.Clipped = string(r[:translateMailText]), true
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	language := answerLanguage(s.hello(ctx).Locale)
	in := prompts.RenderTranslateMailInput(language, m.Subject, text)
	if err := s.inboxModelJSON(cctx, models.PurposeTranslate, prompts.RenderTranslateMail(prompts.Translation{Language: language, Target: lang}), in, min(4000+len([]rune(in))*3, 48000), &t); err != nil {
		return mailTranslation{}, err
	}
	t.Subject, t.Text = strings.TrimSpace(t.Subject), strings.TrimSpace(t.Text)
	if t.Text == "" && text != "" {
		return mailTranslation{}, i18n.ErrEnglish("inbox-errors.translation_empty")
	}
	t.ModelFingerprint = fingerprint
	raw, _ := json.Marshal(t)
	b.translations.put(key, string(raw))
	return t, nil
}

// codeModelQuota: the translation model's account has no quota left (HTTP 429). The call may have been sent (a
// launcher's CLI answered with its limit) or put off (the connection is held for a used-up quota).
const codeModelQuota = "model_quota"

// codeModelBusy: the translation model's connection is held for a busy answer (its account at its concurrency limit,
// the upstream overloaded; ai.ReasonBusy): HTTP 429 with Retry-After, the seconds left of the pause.
const codeModelBusy = "model_busy"

// translateBusyWait is the longest busy pause a translation someone is waiting for sits out in its request
// (translateWaitingOut).
const translateBusyWait = 10 * time.Second

// busyPause is the busy pause err is, nil for any other error (a used-up quota included).
func busyPause(err error) *ai.PausedError {
	var p *ai.PausedError
	if errors.As(err, &p) && p.Reason == ai.ReasonBusy {
		return p
	}
	return nil
}

// translateWaitingOut runs a translation someone is waiting for (the routes; the Inbox's background pass leaves a
// paused one for its next pass). A busy answer holds the model's connection for a few seconds (ai/limit.go: five
// the first time), and the reader used to get a gateway error for a pause they would hardly have noticed: a pause
// of translateBusyWait or less is sat out until it ends, inside ctx's deadline, and the translation is sent once
// more. A longer pause, a deadline that comes first, or a second busy answer is the caller's error (model_busy).
func translateWaitingOut[T any](ctx context.Context, s *Service, route string, run func() (T, error)) (T, error) {
	out, err := run()
	p := busyPause(err)
	if p == nil {
		return out, err
	}
	wait := time.Until(p.Until)
	if wait > translateBusyWait {
		return out, err
	}
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(p.Until) {
		return out, err
	}
	s.logf("translate: %s: %s: %v; sent again when the pause ends", route, codeModelBusy, err)
	if wait > 0 {
		ends := time.NewTimer(wait)
		defer ends.Stop()
		select {
		case <-ctx.Done():
			return out, err
		case <-ends.C:
		}
	}
	if ctx.Err() != nil {
		return out, err
	}
	return run()
}

// writeTranslateError answers a failed translation of route and logs why. Expected service failures keep their own
// code and status. A model that declined the text (ai.ErrRefused) and a used-up quota are the reader's to act on, so
// they get a code and a sentence of their own instead of the gateway error clients word as "try again later" (#18444):
// the same text is declined again, and a quota comes back only when it resets. A connection still held for a busy
// answer (translateWaitingOut sat out a short pause already) is 429 model_busy with Retry-After, the pause left: a
// client may ask once more then (#20110). Anything else stays 502. The manager's answer reaches the client as bytes,
// so the hub's request log never says why it failed: this line does. It holds the error's words, never the text to
// translate.
func (s *Service) writeTranslateError(w http.ResponseWriter, route string, err error) {
	f := translateFailureOf(err)
	if f.gateway {
		s.logf("translate: %s: %v", route, err)
		apierr.Write(w, http.StatusBadGateway, err)
		return
	}
	s.logf("translate: %s: %s: %v", route, f.code, err)
	if f.retryAfter > 0 { // still busy after translateWaitingOut: when to ask again, not a gateway error
		w.Header().Set("Retry-After", strconv.Itoa(f.retryAfter))
	}
	apierr.WriteCode(w, f.status, f.code, f.words)
}

// translateRoutes are the translation's routes (InboxRoutes).
func (s *Service) translateRoutes() {
	s.handle("POST /api/v1/translate/message", func(w http.ResponseWriter, r *http.Request) {
		var in translateRequest
		err := json.NewDecoder(r.Body).Decode(&in)
		if err == nil && s.serveTranslateStream(w, r, in) { // block by block (inbox_translate_stream.go)
			return
		}
		if err != nil || strings.TrimSpace(in.Text) == "" || utf8.RuneCountInString(in.Text) > translateMessageText {
			apierr.Write(w, http.StatusBadRequest, i18n.ErrEnglish("inbox-errors.translation_message_size", i18n.Args{"max": translateMessageText}))
			return
		}
		out, err := translateWaitingOut(r.Context(), s, "message", func() ([]string, error) {
			return s.translateTextsLimit(r.Context(), []string{in.Text}, in.Target, translateMessageText)
		})
		if err != nil {
			s.writeTranslateError(w, "message", err)
			return
		}
		if strings.TrimSpace(out[0]) == "" {
			s.writeTranslateError(w, "message", i18n.ErrEnglish("inbox-errors.translation_empty"))
			return
		}
		apierr.WriteJSON(w, map[string]string{"text": out[0]})
	})
	s.handle("POST /api/v1/translate", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Texts  []string `json:"texts"`
			Target string   `json:"target"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in.Texts) == 0 || len(in.Texts) > translateBatch {
			apierr.Write(w, http.StatusBadRequest, i18n.ErrEnglish("inbox-errors.translation_batch", i18n.Args{"max": translateBatch}))
			return
		}
		out, err := translateWaitingOut(r.Context(), s, "texts", func() ([]string, error) {
			return s.translateTexts(r.Context(), in.Texts, in.Target)
		})
		if err != nil {
			s.writeTranslateError(w, "texts", err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"texts": out})
	})
	s.handle("POST /api/v1/translate/mail", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			AccountID string `json:"account_id"`
			UID       uint32 `json:"uid"`
			Mailbox   string `json:"mailbox"`
			Target    string `json:"target"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.AccountID == "" || in.UID == 0 {
			apierr.Write(w, http.StatusBadRequest, i18n.ErrEnglish("inbox-errors.mail_target_required"))
			return
		}
		if in.Mailbox == "" {
			in.Mailbox = "INBOX"
		}
		ref := assistantwire.InboxMailRef{AccountID: in.AccountID, UID: in.UID, Mailbox: in.Mailbox}
		t, err := translateWaitingOut(r.Context(), s, "mail", func() (mailTranslation, error) { return s.translateMail(r.Context(), ref, in.Target) })
		if err != nil {
			s.writeTranslateError(w, "mail", err)
			return
		}
		apierr.WriteJSON(w, t)
	})
}

// InboxTranslation is one item's translation into one language.
type InboxTranslation struct {
	Subject          string `json:"subject"`
	Preview          string `json:"preview"`
	Text             string `json:"text,omitempty"` // the whole body; not in the list
	Clipped          bool   `json:"clipped,omitempty"`
	ModelFingerprint string `json:"model_fingerprint,omitempty"`
	Of               string `json:"of,omitempty"` // the item's Last it translates
}

// foreignScript reports whether text is in another writing system than target's. Scripts, not languages: English
// mail is translated for a Chinese target, French is not for an English one (both Latin). Too little text says no.
func foreignScript(text, target string) bool {
	var han, kana, hangul, latin, cyrillic, letters int
	for _, r := range text {
		switch {
		case unicode.Is(unicode.Han, r):
			han++
		case unicode.In(r, unicode.Hiragana, unicode.Katakana):
			kana++
		case unicode.Is(unicode.Hangul, r):
			hangul++
		case unicode.Is(unicode.Latin, r):
			latin++
		case unicode.Is(unicode.Cyrillic, r):
			cyrillic++
		default:
			continue
		}
		letters++
	}
	if letters < 12 {
		return false
	}
	share := func(n int) float64 { return float64(n) / float64(letters) }
	switch strings.SplitN(target, "-", 2)[0] {
	case "zh":
		// Latin words inside Chinese mail (names, code) are common: Chinese is a fifth of the letters at least.
		return share(han) < 0.2 || share(kana) > 0.1
	case "ja":
		return share(kana) < 0.05
	case "ko":
		return share(hangul) < 0.2
	case "ru":
		return share(cyrillic) < 0.3
	default:
		return share(latin) < 0.5
	}
}

type translateJob struct {
	it      *InboxItem
	target  string
	account string
	mailbox string
	uid     uint32
	last    string
}

// translateInbox translates what needs it, in the background, one pass at a time.
func (s *Service) translateInbox(ctx context.Context) {
	// Like triageInbox: the pass outlives the caller, since a pull to refresh answers before it is done.
	ctx = context.WithoutCancel(ctx)
	cfg := s.inboxConfig(ctx)
	targets := cfg.Translate
	if len(targets) == 0 {
		return
	}
	fingerprint, err := s.translateFingerprint(ctx)
	b := &s.inbox
	if err != nil || !b.translating.TryLock() {
		return
	}
	b.mu.Lock()
	var jobs []translateJob
	for _, it := range b.items {
		if it.Mail == nil || !it.open() || len(it.Mail.UIDs) == 0 || it.BodyOf != it.Last {
			continue
		}
		for _, t := range targets {
			if have := it.Translations[t]; have != nil && have.Of == it.Last && have.ModelFingerprint == fingerprint {
				continue
			}
			if !foreignScript(it.Title+"\n"+it.Preview, t) {
				continue
			}
			jobs = append(jobs, translateJob{it, t, it.Mail.AccountID, it.Mail.Mailbox, it.Mail.UIDs[len(it.Mail.UIDs)-1], it.Last})
		}
	}
	b.mu.Unlock()
	if len(jobs) == 0 {
		b.translating.Unlock()
		return
	}
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].it.UpdatedAt.After(jobs[j].it.UpdatedAt) }) // newest first
	go func() {
		defer b.translating.Unlock()
		for _, j := range jobs {
			if ctx.Err() != nil {
				return
			}
			allowed, visibilityErr := s.inboxVisibilityModelAllowed(ctx, j.it)
			if visibilityErr != nil {
				s.logf("inbox: translate %s: chat visibility: %v", j.it.ID, visibilityErr)
				return
			}
			if !allowed {
				continue
			}
			t, err := s.translateMailFresh(ctx, assistantwire.InboxMailRef{AccountID: j.account, UID: j.uid, Mailbox: j.mailbox}, j.target, fingerprint)
			if err != nil {
				if paused, _ := modelPaused(err); paused { // the rest wait for the next pass
					return
				}
				s.logf("inbox: translate %s into %s: %v", j.it.ID, j.target, err)
				continue
			}
			b.mu.Lock()
			if j.it.Last != j.last { // new mail in the thread meanwhile: the next pass
				b.mu.Unlock()
				continue
			}
			w := beginWrite(j.it)
			if j.it.Translations == nil {
				j.it.Translations = map[string]*InboxTranslation{}
			}
			j.it.Translations[j.target] = &InboxTranslation{Subject: t.Subject, Preview: clip(oneLine(t.Text), 200), Text: t.Text,
				Clipped: t.Clipped, Of: j.last, ModelFingerprint: t.ModelFingerprint}
			b.settle(w)
			b.mu.Unlock()
			// Undone (#4981), the item holds what its row does: the next pass makes this one again, from the cache.
			s.saveWrites(ctx, []*inboxWrite{w}, "its translation")
		}
	}()
}

// storedMailTranslation is the translation an inbox item keeps of this mail, made by the model fingerprint names.
func (s *Service) storedMailTranslation(ctx context.Context, ref assistantwire.InboxMailRef, target, fingerprint string) (mailTranslation, bool) {
	if s.inboxReady(ctx) != nil {
		return mailTranslation{}, false
	}
	b := &s.inbox
	b.mu.Lock()
	defer b.mu.Unlock()
	folder := assistantwire.MailFolderKey(ref.AccountID, ref.Mailbox)
	for _, it := range b.items {
		m := it.Mail
		if m == nil || m.folderKey() != folder || len(m.UIDs) == 0 || m.UIDs[len(m.UIDs)-1] != ref.UID {
			continue
		}
		if t := it.Translations[target]; t != nil && t.Of == it.Last && t.Text != "" && t.ModelFingerprint == fingerprint {
			return mailTranslation{Subject: t.Subject, Text: t.Text, Clipped: t.Clipped, ModelFingerprint: fingerprint}, true
		}
	}
	return mailTranslation{}, false
}
