package botguard

import (
	"context"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/botcard"
)

// PlainTextFallbackMaxBytes caps the last-resort plain-text fallback when even rich text is refused.
const PlainTextFallbackMaxBytes = 30000

// MessageSender is the minimal send/reply surface needed for card and fallback delivery.
type MessageSender interface {
	Send(ctx context.Context, idType, id, msgType, content, uuid string) (string, error)
	Reply(ctx context.Context, messageID, msgType, content, uuid string, inThread bool) (string, error)
}

// CutUTF8 truncates s to at most n bytes without splitting a UTF-8 rune.
func CutUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// ReplyOrSend replies to replyTo when its parent still stands, or sends into chatID when replyTo is "".
// A definitive 230011/230110 (parent withdrawn/deleted) reroutes the same content to a chat send with a
// fresh one-shot key and rerouted=true unless noDetour is set; transport and other failures return untouched.
func ReplyOrSend(ctx context.Context, api MessageSender, chatID, replyTo, msgType, content, replyUUID string, inThread, noDetour bool, logf func(string, ...any)) (id string, rerouted bool, err error) {
	if replyTo == "" {
		id, err = api.Send(ctx, "chat_id", chatID, msgType, content, SendUUID())
		return
	}
	id, err = api.Reply(ctx, replyTo, msgType, content, replyUUID, inThread)
	if !botcard.MessageGone(err) {
		return
	}
	if noDetour {
		if logf != nil {
			logf("bots: parent message %s was withdrawn or deleted; not resending the reply into chat %s (the caller asked not to)", replyTo, chatID)
		}
		return
	}
	if logf != nil {
		logf("bots: parent message %s was withdrawn or deleted; resending the answer into chat %s", replyTo, chatID)
	}
	id, err = api.Send(ctx, "chat_id", chatID, msgType, content, SendUUID())
	rerouted = true
	return
}

// PostCard delivers an interactive card with stepwise content-rejection degradation (strip images, strip
// link buttons, rich-text fallback, neutralized plain-text fallback) and single-shot recovery from gateway
// empty HTTP 403 rejections via QuoteInlineCode.
func PostCard(
	ctx context.Context,
	api MessageSender,
	chatID, replyTo, card, fallback, key string,
	inThread, noDetour bool,
	defaultFallback func() string,
	rememberKind func(id, kind string),
	logf func(string, ...any),
) (string, error) {
	log := func(format string, args ...any) {
		if logf != nil {
			logf(format, args...)
		}
	}
	key = CutUTF8(key, MaxUUID-4)
	uuidFor := func(kind, content string) string {
		switch {
		case key != "":
			return "k:" + key + ":" + kind
		case replyTo != "":
			return ReplyUUID(replyTo, kind, content, inThread)
		default:
			return SendUUID()
		}
	}
	send := func(typ, content, uuid string) (string, error) {
		var id string
		var rerouted bool
		var err error
		if replyTo == "" && key != "" {
			id, err = api.Send(ctx, "chat_id", chatID, typ, content, uuid)
		} else {
			id, rerouted, err = ReplyOrSend(ctx, api, chatID, replyTo, typ, content, uuid, inThread, noDetour, logf)
			if rerouted {
				replyTo = ""
			}
		}
		if err == nil && id != "" && rememberKind != nil {
			rememberKind(id, typ)
		}
		return id, err
	}
	sendPlainText := func(text, kind string) (string, error) {
		plain := botcard.NeutralizeLarkAtTags(text)
		if len(plain) > PlainTextFallbackMaxBytes {
			plain = CutUTF8(plain, PlainTextFallbackMaxBytes) + "…"
		}
		return send(botcard.TypeText, botcard.TextContent(plain), uuidFor(kind, plain))
	}
	recoverEmpty403 := func(origErr error, plainOnly bool) (string, error) {
		quoted, ok := botcard.QuoteInlineCode(fallback)
		if !ok {
			return "", origErr
		}
		log("bots: delivery refused with empty HTTP 403 (%v); retrying once with quoted inline code", origErr)
		if plainOnly {
			id, plainErr := sendPlainText(quoted, "q")
			if plainErr != nil {
				log("bots: quoted plain text recovery failed (code=%d: %v)", botcard.ErrorCode(plainErr), plainErr)
			}
			return id, plainErr
		}
		id, postErr := send(botcard.TypePost, botcard.PostMarkdown(quoted), uuidFor("q", quoted))
		if postErr == nil {
			return id, nil
		}
		if botcard.PostRejected(postErr) {
			log("bots: quoted rich text recovery refused (code=%d: %v); sending it as plain text", botcard.ErrorCode(postErr), postErr)
			id, plainErr := sendPlainText(quoted, "p")
			if plainErr != nil {
				log("bots: quoted plain text recovery failed (code=%d: %v)", botcard.ErrorCode(plainErr), plainErr)
			}
			return id, plainErr
		}
		log("bots: quoted rich text recovery failed (code=%d: %v)", botcard.ErrorCode(postErr), postErr)
		return id, postErr
	}
	id, err := send(botcard.TypeInteractive, card, uuidFor("c", card))
	if err == nil {
		return id, nil
	}
	if !botcard.CardRejected(err) {
		if botcard.GatewayEmpty403(err) {
			return recoverEmpty403(err, false)
		}
		return id, err
	}
	if strippedImg, ok := botcard.StripImages(card); ok {
		log("bots: card refused (code=%d: %v); retrying without images", botcard.ErrorCode(err), err)
		card = strippedImg
		id, err = send(botcard.TypeInteractive, card, uuidFor("i", card))
		if err == nil {
			return id, nil
		}
		if !botcard.CardRejected(err) {
			if botcard.GatewayEmpty403(err) {
				return recoverEmpty403(err, false)
			}
			return id, err
		}
	}
	if stripped, ok := botcard.StripLinkButtons(card); ok {
		log("bots: card refused (code=%d: %v); retrying without link buttons", botcard.ErrorCode(err), err)
		id, err = send(botcard.TypeInteractive, stripped, uuidFor("s", stripped))
		if err == nil {
			return id, nil
		}
		if !botcard.CardRejected(err) {
			if botcard.GatewayEmpty403(err) {
				return recoverEmpty403(err, false)
			}
			return id, err
		}
	}
	log("bots: card refused (code=%d: %v); sending it as rich text", botcard.ErrorCode(err), err)
	if fallback == "" && defaultFallback != nil {
		fallback = defaultFallback()
	}
	id, err = send(botcard.TypePost, botcard.PostMarkdown(fallback), uuidFor("f", fallback))
	if err == nil {
		return id, nil
	}
	if botcard.PostRejected(err) {
		log("bots: rich text fallback refused (code=%d: %v); sending it as plain text", botcard.ErrorCode(err), err)
		id, plainErr := sendPlainText(fallback, "t")
		if plainErr == nil {
			return id, nil
		}
		if botcard.GatewayEmpty403(plainErr) {
			return recoverEmpty403(plainErr, true)
		}
		log("bots: plain text fallback failed (code=%d: %v)", botcard.ErrorCode(plainErr), plainErr)
		return id, plainErr
	}
	if botcard.GatewayEmpty403(err) {
		return recoverEmpty403(err, false)
	}
	log("bots: rich text fallback failed (code=%d: %v)", botcard.ErrorCode(err), err)
	return id, err
}
