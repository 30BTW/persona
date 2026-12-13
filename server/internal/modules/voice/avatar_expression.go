package voice

import (
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Which expression the avatar shows with a reply (docs/assistant/voice.md 5.13 "Controls"): a rule on the reply's
// opening, its first sentence, as the TTS was given it (or the upstream's caption says it) by the time its audio goes
// to the avatar. Nothing is asked of the model and nothing waits: the text is there before the audio it is spoken in,
// and the expression goes on the session's sender right before the reply's stream, so it starts with the reply's first
// sound. The rule knows tones, not avatars: each tone lists the contract's expression names that show it, preferred
// first, and the first one the service declared is sent; a reply with none of the cues, or a service that declared
// none of the names, sends nothing.

// avatarLeadMost is how much of a reply's opening the rule reads, in runes.
const avatarLeadMost = 80

// avatarTone is one tone a reply's opening can have: the expressions that show it (the contract's v1 names, the
// preferred first), and its cues. words are English, whole words or phrases in lower case; marks are found anywhere
// (Chinese, Japanese, emoji: the model's own words, not text shown to anyone); start cues count only at the reply's
// very start (an answer's "yes"). No names: a tone that shows nothing (an apology, bad news), which ends the search.
type avatarTone struct {
	names []string
	words []string
	marks []string
	start bool
}

// avatarTones are tried in this order; the first with a cue in the opening is the reply's.
var avatarTones = []avatarTone{
	{ // sorry or bad news: no smile, no nod
		words: []string{"sorry", "unfortunately", "i'm afraid", "i apologize", "apologies"},
		marks: []string{"对不起", "抱歉", "不好意思", "遗憾", "可惜", "すみません", "ごめん", "申し訳", "残念"}, // i18n-ignore: the model's words
	},
	{ // surprise
		names: []string{"surprised", "eyes_wide"},
		words: []string{"wow", "whoa", "woah", "oh my", "no way", "amazing", "incredible", "unbelievable", "what a surprise"},
		marks: []string{"哇", "天哪", "天啊", "我的天", "居然", "竟然", "没想到", "真的吗", "不会吧", "惊讶", "吃惊", // i18n-ignore: the model's words
			"えっ", "わあ", "うわ", "まさか", "びっくり", "驚", "😮", "😲", "😯", "🤯"}, // i18n-ignore: the model's words
	},
	{ // joy, thanks, a laugh
		names: []string{"smile"},
		words: []string{"haha", "hahaha", "hehe", "lol", "glad", "happy", "great", "awesome", "wonderful", "fantastic",
			"congrats", "congratulations", "thanks", "thank you", "you're welcome", "nice", "love", "yay", "delighted",
			"excellent", "perfect"},
		marks: []string{"哈哈", "嘿嘿", "嘻嘻", "太好了", "真好", "开心", "高兴", "恭喜", "谢谢", "感谢", "不客气", "真棒", "好棒", // i18n-ignore: the model's words
			"太棒", "喜欢", "はは", "ふふ", "よかった", "良かった", "嬉しい", "うれしい", "おめでとう", "ありがとう", // i18n-ignore: the model's words
			"どういたしまして", "楽しい", "素敵", "すてき", "最高", "😊", "😄", "😀", "😁", "🙂", "😆", "🥳", "😂"}, // i18n-ignore: the model's words
	},
	{ // yes: an answer that agrees or takes it on
		names: []string{"nod", "smile"},
		words: []string{"yes", "yeah", "yep", "sure", "okay", "ok", "exactly", "absolutely", "definitely", "certainly",
			"of course", "got it", "understood", "alright", "all right", "will do", "sounds good", "indeed", "correct",
			"agreed"},
		marks: []string{"好的", "好啊", "好呀", "好嘞", "好", "可以", "没问题", "对", "是的", "明白", "收到", "当然", "行", "嗯嗯", // i18n-ignore: the model's words
			"はい", "ええ", "うん", "わかりました", "分かりました", "了解", "もちろん", "承知", "かしこまりました"}, // i18n-ignore: the model's words
		start: true,
	},
	{ // thinking it over, not sure
		names: []string{"thinking", "tilt"},
		words: []string{"hmm", "hmmm", "let me think", "let me see", "let me check", "i think", "i guess", "maybe",
			"perhaps", "probably", "not sure", "i wonder", "it depends", "good question"},
		marks: []string{"让我想想", "我想想", "想一想", "我看看", "让我看看", "我查一下", "也许", "或许", "大概", "可能", "不确定", // i18n-ignore: the model's words
			"说不准", "うーん", "えーと", "ええと", "えっと", "そうですね", "考えて", "かもしれ", "たぶん", "多分", "🤔"}, // i18n-ignore: the model's words
	},
}

// avatarAsking is the tone of an opening that asks the user something (its first sentence is a question).
var avatarAsking = []string{"tilt", "thinking"}

// avatarLeadEnds are what ends a reply's first sentence.
const avatarLeadEnds = ".!?。！？…\n" // i18n-ignore: CJK sentence-end punctuation for tone detection, not UI text

// avatarLead is text's opening: its first sentence with what ends it, at most avatarLeadMost runes, trimmed.
func avatarLead(text string) string {
	text = strings.TrimSpace(text)
	n := 0
	for i, r := range text {
		if n == avatarLeadMost {
			return text[:i]
		}
		n++
		if strings.ContainsRune(avatarLeadEnds, r) {
			end := i + utf8.RuneLen(r)
			for end < len(text) { // "!?", "……": the end is all of it
				next, size := utf8.DecodeRuneInString(text[end:])
				if !strings.ContainsRune(avatarLeadEnds, next) {
					break
				}
				end += size
			}
			return text[:end]
		}
	}
	return text
}

// avatarLeadReady: text has a whole first sentence, or as much as the rule reads.
func avatarLeadReady(text string) bool {
	text = strings.TrimSpace(text)
	return strings.ContainsAny(text, avatarLeadEnds) || utf8.RuneCountInString(text) >= avatarLeadMost
}

// avatarExpressionFor is the expression a reply that begins with text shows, among the ones the service declared
// ("" none).
func avatarExpressionFor(text string, declared []string) string {
	if len(declared) == 0 {
		return ""
	}
	lead := avatarLead(text)
	if lead == "" {
		return ""
	}
	words := " " + strings.Join(strings.FieldsFunc(strings.ToLower(lead), func(r rune) bool {
		return !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '\'' || r == '’')
	}), " ") + " "
	words = strings.ReplaceAll(words, "’", "'")
	for _, tone := range avatarTones {
		if !tone.cued(lead, words) {
			continue
		}
		return firstDeclared(tone.names, declared)
	}
	// i18n-ignore: full-width question mark for tone detection, not UI text
	if strings.HasSuffix(lead, "?") || strings.HasSuffix(lead, "？") {
		return firstDeclared(avatarAsking, declared)
	}
	return ""
}

// cued: the opening (lead as said, words its English words between single spaces) has one of the tone's cues.
func (t avatarTone) cued(lead, words string) bool {
	for _, w := range t.words {
		if t.start && strings.HasPrefix(words, " "+w+" ") || !t.start && strings.Contains(words, " "+w+" ") {
			return true
		}
	}
	for _, m := range t.marks {
		if !t.start {
			if strings.Contains(lead, m) {
				return true
			}
			continue
		}
		rest, ok := strings.CutPrefix(lead, m)
		if !ok {
			continue
		}
		// One character alone ("好", "对", "行") is the answer only before a pause: "对不起" and "行程" are not.
		if r, _ := utf8.DecodeRuneInString(rest); utf8.RuneCountInString(m) > 1 || rest == "" || unicode.IsPunct(r) ||
			unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

// firstDeclared is the first of names the service declared ("" none).
func firstDeclared(names, declared []string) string {
	for _, n := range names {
		if slices.Contains(declared, n) {
			return n
		}
	}
	return ""
}

// avatarExpressNew chooses the expression of reply t as it begins at the avatar (mu held): from what its TTS turn was
// given so far, or the upstream's caption of it once its first sentence came (avatarUpText chooses it later
// otherwise). Without expressions declared, or with controls refused, it shows none; nor within avatarAskedHold of
// an expression the user asked for (the avatar_expression tool, avatar_controls.go), which it would replace.
func (c *conversation) avatarExpressNew(t *avatarTurn) {
	a := c.av
	if len(a.ctl.expressions) == 0 || a.ctlOff || !a.asked.IsZero() && time.Since(a.asked) < avatarAskedHold {
		t.exprSet = true
		return
	}
	switch {
	case t.tts != 0:
		if tt := c.ttsTurnLocked(t.tts); tt != nil {
			t.expr, t.exprSet = avatarExpressionFor(tt.lead, a.ctl.expressions), true
		}
	case a.upLeadDone:
		t.expr, t.exprSet = avatarExpressionFor(a.upLead, a.ctl.expressions), true
	}
}

// avatarOpenTurn queues reply t's stream at the avatar (mu held), with its expression right before it: the expression
// lands on the reply's first audio.
func (c *conversation) avatarOpenTurn(t *avatarTurn) {
	a := c.av
	if t.expr != "" {
		c.avatarControl(avatarCtlExpression, t.expr, map[string]any{"name": t.expr}, nil)
		t.expr = ""
	}
	a.send.add(avatarOp{kind: opOpen, turn: t, rate: t.rate})
}

// avatarUpText takes a piece of the upstream's caption of its reply (a call without TTS; mu held): once its first
// sentence is in, the reply's expression is chosen, and sent at once when its stream is open already (it lands where
// the reply's audio has reached at the avatar). Only on a service that marks its replies: without that, a caption
// cannot be told to belong to the reply the avatar speaks.
func (c *conversation) avatarUpText(text string, replace, final bool) {
	a := c.av
	if !c.turnsEnd || a.upLeadDone {
		return
	}
	if replace {
		a.upLead = text
	} else if utf8.RuneCountInString(a.upLead) < avatarLeadMost {
		a.upLead += text
	}
	if !final && !avatarLeadReady(a.upLead) {
		return
	}
	a.upLeadDone = true
	t := a.up
	if t == nil || t.exprSet {
		return // its audio has not gone to the avatar yet: chosen as it does (avatarExpressNew)
	}
	c.avatarExpressNew(t)
	if !t.waiting && t.expr != "" && a.send != nil {
		c.avatarControl(avatarCtlExpression, t.expr, map[string]any{"name": t.expr}, nil)
		t.expr = ""
	}
}
