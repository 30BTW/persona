package voice

import (
	"fmt"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/prompts"
	"slices"
	"strings"
	"time"
)

type line struct {
	id, text, source string
	at               time.Time // a user's line: when they stopped saying it; the model's: when it began
	startedAt        time.Time // a user's line: when they began saying/typing it (uniform across open and closed lines)
	typed            bool      // a user's line the owner typed, never a caption (trusted when echo cancellation is off)
	echoed           bool      // a caption captured or updated while the app records without echo cancellation: never owner speech
	shown            bool      // a frame of it with words went to the app
	// before is, on a user's line, the model's line it goes before in the app ("" at the end; protocol 2, #5673): its
	// caption came after the model began to answer it.
	before string
}

// show tells the app line l (role's) as it is, once it has words: a line that never had any is never shown, not even
// its end (#5587: a reply that only called a tool came as whitespace, and the app got a final caption of "").
func (c *conversation) show(l *line, role string, final bool) {
	text := strings.TrimSpace(l.text)
	if text == "" && !l.shown {
		return
	}
	l.shown = true
	f := map[string]any{"type": "transcript", "id": l.id, "role": role, "text": text, "final": final}
	if l.before != "" {
		f["before"] = l.before
	}
	c.sendApp(f)
}

// shownLine is a line of the model's the app has, as placeUser goes by it.
type shownLine struct {
	id string
	at time.Time
}

// tailMost is the most of the model's lines since the user's last one that placeUser keeps: a caption is at most
// captionLateMost late, and the model does not begin that many lines in that time.
const tailMost = 8

// heardLine is a line of what was said, with its line's at (zero: not known, a line the app handed back)
// and startedAt (when the user began saying/typing it).
type heardLine struct {
	prompts.VoiceLine
	at        time.Time
	startedAt time.Time
	typed     bool // a user's line the owner typed, never a caption
	echoed    bool // a caption captured or updated while the app records without echo cancellation
}

// captionLateMost is the longest a user's caption comes after the voice it is of: the measured service sends the whole
// line 1.2–1.4 s after they stop (docs/lessons/voice.md "Timeline"). The app's voice older than that is of something
// before the caption (a line too quiet for the energy rule): the caption is then placed as it came.
const captionLateMost = 3 * time.Second

// captionHeldMost is the longest the caption of a new line of the user's comes after the voice it is of when nothing
// of theirs (a caption, a typed line) came since that voice: when the model's reply only calls a tool (a status), the
// measured service holds the user's caption until the reply that speaks, after the call's result (3.3 and 3.5 s after
// they stopped in 2 of 5 runs, #5673; 4.2 s in #5672). The app's voice older than that is of something else.
const captionHeldMost = 10 * time.Second

// remember adds a finished line to what was said (mu held), in the order it was said.
func (c *conversation) remember(role, text string, at time.Time) {
	c.rememberStarted(role, text, at, at)
}

func (c *conversation) rememberTyped(role, text string, at time.Time) {
	c.rememberStartedTyped(role, text, at, at, true, false)
}

func (c *conversation) rememberStarted(role, text string, at, startedAt time.Time) {
	c.rememberStartedTyped(role, text, at, startedAt, false, false)
}

func (c *conversation) rememberStartedTyped(role, text string, at, startedAt time.Time, typed, echoed bool) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	if startedAt.IsZero() {
		startedAt = at
	}
	if typed {
		echoed = false
	}
	c.history = place(c.history, heardLine{VoiceLine: prompts.VoiceLine{Role: role, Text: text}, at: at, startedAt: startedAt, typed: typed, echoed: echoed})
	if len(c.history) > historyLines {
		c.history = c.history[len(c.history)-historyLines:]
	}
}

// place adds l to lines in the order they were said. The user's caption comes after they stop, often after the model
// has begun to answer them (docs/lessons/voice.md "Timeline"): a user's line goes before the model's lines at the end
// that began after the user stopped saying it. Never before another line of the user's, nor a line whose time is not
// known.
func place(lines []heardLine, l heardLine) []heardLine {
	i := len(lines)
	if l.Role == "user" && !l.at.IsZero() {
		for i > 0 && lines[i-1].Role == "assistant" && !lines[i-1].at.IsZero() && lines[i-1].at.After(l.at) {
			i--
		}
	}
	return slices.Insert(lines, i, l)
}

func voiceLines(lines []heardLine) []prompts.VoiceLine {
	out := make([]prompts.VoiceLine, len(lines))
	for i, l := range lines {
		out[i] = l.VoiceLine
	}
	return out
}

// spokeAt is when the user stopped saying what a caption arriving at now is of (mu held): the app's audio last had
// their voice in it, unless that is too long ago to be it or there is none (no audio: now). Too long ago is past
// captionLateMost; for the first caption of a line, when nothing of the user's came since that voice (gate.user: it
// has had no caption yet), past captionHeldMost.
func (c *conversation) spokeAt(now time.Time) time.Time {
	v := c.pace.voice
	switch {
	case v.IsZero() || v.After(now):
		return now
	case now.Sub(v) <= captionLateMost:
		return v
	case c.user == nil && v.After(c.gate.user) && now.Sub(v) <= captionHeldMost:
		return v
	}
	return now
}

// userText adds to the user's line; spoke is when they stopped saying text (zero for no text). When it ends the line
// (final), it returns when the user stopped saying it (zero: no line ended).
//
// The measured service sends the caption 1.2–1.4 s after they stop, often after the model began to answer them
// (docs/lessons/voice.md "Timeline"). On protocol 2 such a line goes before the model's lines that began after spoke
// (placeUser: the frame's before), and the model's line still open is not ended by it where the service ends the
// model's turns itself (turnsEnd): the rest of the answer stays in the same line (#5673). Without that the caption is
// the only end the model's line has, and it still ends it. Protocol 1's frames are as they always were.
func (c *conversation) userText(text string, replace, final bool, spoke time.Time) time.Time {
	return c.userTextAt(clock(), text, replace, final, spoke)
}

// userTextAt is userText with the caller's arrival time, so one event path never calls clock() twice.
func (c *conversation) userTextAt(now time.Time, text string, replace, final bool, spoke time.Time) time.Time {
	return c.userTextWithIDAt(now, "", text, replace, final, spoke)
}

// userTextTyped adds a line the owner typed; unlike a caption it is always
// trusted as the owner's words, even when the app records without echo
// cancellation (gate.echoes).
func (c *conversation) userTextTyped(text string, now time.Time) time.Time {
	return c.userTextWithIDSourceAt(now, "", text, true, true, now, true)
}

// speechStartAt returns when the user began saying the utterance whose speech ended at spoke (mu held).
func (c *conversation) speechStartAt(now, spoke time.Time) time.Time {
	if !c.pace.voiceStart.IsZero() && !c.pace.voice.IsZero() && !spoke.IsZero() && spoke.Equal(c.pace.voice) {
		return c.pace.voiceStart
	}
	if !spoke.IsZero() {
		return spoke
	}
	return now
}

// userTextWithID is userText with the upstream item's id when it has one (dictation); ordinary calls allocate their
// own caption ids, as before.
func (c *conversation) userTextWithID(upstreamID, text string, replace, final bool, spoke time.Time) time.Time {
	return c.userTextWithIDAt(clock(), upstreamID, text, replace, final, spoke)
}

// userTextWithIDAt is userTextWithID with the caller's arrival time.
func (c *conversation) userTextWithIDAt(now time.Time, upstreamID, text string, replace, final bool, spoke time.Time) time.Time {
	return c.userTextWithIDSourceAt(now, upstreamID, text, replace, final, spoke, false)
}

// firstCaptionAfterEchoes reports whether a caption arriving now is the first one after the no-AEC interval ended:
// no open caption and no trusted user line, typed line or detected voice since echoesEndedAt (mu held). That matches
// spokeAt's captionHeldMost condition: the service may hold a first caption 3.3-4.2 s, longer than captionLateMost.
func (c *conversation) firstCaptionAfterEchoes(ended time.Time) bool {
	if c.user != nil {
		return false
	}
	if c.gate.user.After(ended) || c.gate.typed.After(ended) || c.gate.voice.After(ended) {
		return false
	}
	for i := len(c.history) - 1; i >= 0; i-- {
		l := c.history[i]
		if l.Role == "user" && !l.echoed && strings.TrimSpace(l.Text) != "" && l.startedAt.After(ended) {
			return false
		}
	}
	return true
}

// captionEchoed reports whether a caption arriving at now may come from audio recorded while the app had no echo
// cancellation (mu held): while echoes is on, or after the no-AEC interval ended (gate.echoesEndedAt) when its speech
// began or ended at or before that boundary, or when it carries no speech time and arrives within captionLateMost
// (captionHeldMost for the first caption after the interval).
func (c *conversation) captionEchoed(now, startedAt, spoke time.Time) bool {
	if c.gate.echoes {
		return true
	}
	ended := c.gate.echoesEndedAt
	if ended.IsZero() {
		return false
	}
	if !startedAt.IsZero() && !startedAt.After(ended) {
		return true
	}
	if !spoke.IsZero() && !spoke.After(ended) {
		return true
	}
	arrivalOnly := (spoke.IsZero() || spoke.Equal(now)) && (startedAt.IsZero() || startedAt.Equal(now))
	if !arrivalOnly {
		return false
	}
	window := captionLateMost
	if c.firstCaptionAfterEchoes(ended) {
		window = captionHeldMost
	}
	return !now.After(ended.Add(window))
}

func (c *conversation) userTextWithIDSource(upstreamID, text string, replace, final bool, spoke time.Time, typed bool) time.Time {
	return c.userTextWithIDSourceAt(clock(), upstreamID, text, replace, final, spoke, typed)
}

// captionLineEchoed reports whether a caption for spoke arriving at now is echoed (mu held), using an open line's
// original speech start when one exists; a line already marked echoed stays echoed for every later delta.
func (c *conversation) captionLineEchoed(now, spoke time.Time) bool {
	if c.user != nil && c.user.echoed {
		return true
	}
	startedAt := c.speechStartAt(now, spoke)
	if c.user != nil && !c.user.startedAt.IsZero() {
		startedAt = c.user.startedAt
	}
	return c.captionEchoed(now, startedAt, spoke)
}

func (c *conversation) userTextWithIDSourceAt(now time.Time, upstreamID, text string, replace, final bool, spoke time.Time, typed bool) time.Time {
	if c.user == nil {
		if strings.TrimSpace(text) == "" { // no words: no line (#5587)
			return time.Time{}
		}
		before := ""
		if c.version >= 2 {
			before = c.placeUser(spoke)
		}
		if before == "" || !c.turnsEnd {
			c.closeAsst()
		}
		c.userSeq++
		id := upstreamID
		if id == "" {
			id = fmt.Sprintf("u%d", c.userSeq)
		}
		startedAt := c.speechStartAt(now, spoke)
		c.user = &line{id: id, before: before, startedAt: startedAt, typed: typed, echoed: !typed && c.captionEchoed(now, startedAt, spoke)}
	}
	if replace {
		c.user.text = text
	} else {
		c.user.text += text
	}
	if strings.TrimSpace(text) != "" && !spoke.IsZero() {
		c.user.at = spoke
		if c.user.startedAt.IsZero() {
			c.user.startedAt = c.speechStartAt(now, spoke)
		}
	}
	if typed {
		c.user.typed, c.user.echoed = true, false
	} else if c.captionEchoed(now, c.user.startedAt, spoke) {
		c.user.echoed = true // a caption written while or for no-AEC audio stays echoed
	}
	c.show(c.user, "user", final)
	if !final {
		return time.Time{}
	}
	c.rememberStartedTyped("user", c.user.text, c.user.at, c.user.startedAt, c.user.typed, c.user.echoed)
	c.keep("user", c.user.text, c.user.at)
	at := c.user.at
	c.user = nil
	return at
}

// closeUser ends the user's open line, a caption of what they said: the model owes an answer to it (nudge.go).
func (c *conversation) closeUser() {
	c.closeUserAt(clock())
}

// closeUserAt is closeUser with the caller's arrival time.
func (c *conversation) closeUserAt(now time.Time) {
	if c.user != nil {
		c.userLineDone(c.userTextAt(now, "", false, true, time.Time{}))
	}
}

// placeUser is the model's line a new line of the user's, of what they stopped saying at spoke, goes before in the app
// (mu held; "" for at the end): the first of the model's lines after the user's last one from which all began after
// spoke, as place puts it in what was said. Those stay after the new line, the others are before it now: a later
// caption never goes before this one.
func (c *conversation) placeUser(spoke time.Time) string {
	i := len(c.tail)
	for i > 0 && !spoke.IsZero() && c.tail[i-1].at.After(spoke) {
		i--
	}
	before := ""
	if i < len(c.tail) {
		before = c.tail[i].id
	}
	c.tail = slices.Clone(c.tail[i:])
	return before
}

// asstText: source "transcript" or "text" for a service that sends the model's words both ways (only one is shown).
func (c *conversation) asstText(text string, replace, final bool, source string) {
	if source == "transcript" {
		c.sawTranscript = true
	} else if source == "text" && c.sawTranscript {
		return
	}
	if c.asst == nil {
		if strings.TrimSpace(text) == "" { // no words: no line (a reply that only calls a tool may begin with whitespace, #5587)
			return
		}
		c.closeUser()
		c.asstSeq++
		c.asst = &line{id: fmt.Sprintf("a%d", c.asstSeq), source: source, at: time.Now()}
		if c.version >= 2 { // it has words: it is shown below
			if c.tail = append(c.tail, shownLine{id: c.asst.id, at: c.asst.at}); len(c.tail) > tailMost {
				c.tail = c.tail[len(c.tail)-tailMost:]
			}
		}
	}
	if source == "transcript" && c.asst.source == "text" {
		c.asst.text, c.asst.source = "", source
	}
	if replace {
		c.asst.text = text
	} else {
		c.asst.text += text
	}
	c.show(c.asst, "assistant", final)
	if final {
		c.remember("assistant", c.asst.text, c.asst.at)
		c.keep("assistant", c.asst.text, c.asst.at)
		c.asst = nil
	}
}

func (c *conversation) closeAsst() {
	if c.asst != nil {
		c.asstText("", false, true, c.asst.source)
	}
	if c.tts != nil && !c.turnsEnd && c.ttsCurGen != 0 {
		c.endTTSTextLocked()
	}
}

// recent is the conversation's last n lines in the order they were said, the user's line still open (its caption so
// far) among them.
func (c *conversation) recent(n int) []prompts.VoiceLine {
	lines := slices.Clone(c.history)
	if c.user != nil && strings.TrimSpace(c.user.text) != "" {
		lines = place(lines, heardLine{VoiceLine: prompts.VoiceLine{Role: "user", Text: strings.TrimSpace(c.user.text)}, at: c.user.at, startedAt: c.user.startedAt, typed: c.user.typed, echoed: c.user.echoed})
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return clipHistory(voiceLines(lines))
}

func (c *conversation) lastUserLine() string {
	if c.user != nil && strings.TrimSpace(c.user.text) != "" {
		return strings.TrimSpace(c.user.text)
	}
	for i := len(c.history) - 1; i >= 0; i-- {
		if c.history[i].Role == "user" {
			return c.history[i].Text
		}
	}
	return ""
}

// ownerLineTrusted reports whether a user line proves the owner spoke (mu held): typed lines always do, and captions
// only when they were never echoed and the app currently records with echo cancellation (gate.echoes false).
func ownerLineTrusted(typed, echoed, echoes bool) bool {
	return !echoed && (typed || !echoes)
}

// lastUserLineAfter returns the latest owner transcript/typed line whose speech start time is strictly after since (mu held).
// Both open captions and closed history entries compare startedAt uniformly (never caption arrival time). Captions
// captured or updated while the app records without echo cancellation stay echoed forever, even after AEC is turned on.
func (c *conversation) lastUserLineAfter(since time.Time) (string, bool) {
	if c.user != nil && strings.TrimSpace(c.user.text) != "" && c.user.startedAt.After(since) &&
		ownerLineTrusted(c.user.typed, c.user.echoed, c.gate.echoes) {
		return strings.TrimSpace(c.user.text), true
	}
	for i := len(c.history) - 1; i >= 0; i-- {
		if c.history[i].Role == "user" && c.history[i].startedAt.After(since) && strings.TrimSpace(c.history[i].Text) != "" &&
			ownerLineTrusted(c.history[i].typed, c.history[i].echoed, c.gate.echoes) {
			return strings.TrimSpace(c.history[i].Text), true
		}
	}
	return "", false
}

// hasUserSpoken reports whether the owner has spoken or typed at least one turn in this call (mu held). A caption
// captured or updated while the app records without echo cancellation stays echoed and never counts; typed lines and
// detected own voice (gate.voice) always count, and normal captions count while echo cancellation is on.
func (c *conversation) hasUserSpoken() bool {
	if !c.gate.typed.IsZero() || !c.gate.voice.IsZero() {
		return true
	}
	if c.user != nil && strings.TrimSpace(c.user.text) != "" && ownerLineTrusted(c.user.typed, c.user.echoed, c.gate.echoes) {
		return true
	}
	for i := len(c.history) - 1; i >= 0; i-- {
		if c.history[i].Role == "user" && strings.TrimSpace(c.history[i].Text) != "" &&
			ownerLineTrusted(c.history[i].typed, c.history[i].echoed, c.gate.echoes) {
			return true
		}
	}
	return false
}

func clipHistory(lines []prompts.VoiceLine) []prompts.VoiceLine {
	out := make([]prompts.VoiceLine, len(lines))
	for i, l := range lines {
		out[i] = prompts.VoiceLine{Role: l.Role, Text: clipRunes(l.Text, 200)}
	}
	return out
}
