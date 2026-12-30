"""When a visitor's request may be answered for the owner (settings guest_reply_delay_seconds,
guest_owner_takeover_cooldown_seconds and guest_followup_debounce_seconds). Off by default: with a delay of 0 the
connector never creates a GuestPace and hands every request over at once.

Each conversation (a direct chat, a group's main stream, or one topic) moves on its own:

    idle    -- request -->                      waiting   the visitor's messages collect; nothing reaches the hub
    waiting -- delay over, owner not seen -->   asked     one request with all of them goes to the hub
    asked   -- the answer was really sent -->   hosted    follow-ups skip the delay and only wait out the debounce
    hosted  -- no traffic for idle_hours -->    idle
    waiting, asked, hosted -- owner seen -->    yielded   everything pending is dropped, an answer being written is not
                                                          sent, and new requests stay unanswered until the cooldown ends
    yielded -- cooldown over -->                idle

In a group every visitor waits and is hosted separately, because the hub keeps identity, quota and history per visitor,
while the owner showing up counts for everybody in that conversation.

What shows the owner, and how each is observed:

- A message of the account that is not an AI answer. Pushed at once (observe). The long connection may have been down, or
  have skipped one, so Feishu is asked too: in the main stream for every position not seen yet, in a topic for its newest
  messages right before a handover. AI answers are told apart by the message id kept for each send, or the AI
  disclosure they end with (Connector._is_outgoing). A message the owner confirmed in Persona counts as the owner's.
- The owner's reaction on a message of this exchange, and an edit or recall of an AI answer. The long connection does not
  hand these to the program, so they are polled, and always read once more right before a handover. While a request
  waits, the conversation's last few AI answers from before are watched too. What they already carried when first looked
  at says nothing, only a change does.
- The owner reading a waiting message. Only before the first answer: reading along while hosted changes nothing.
  In the main stream (direct chat or group) that is the chat's read position reaching the message's position. A
  position something we sent into the same stream may have moved is not taken for the owner's.
  Replies inside a topic all share one non-positive position on the chat's scale, so the chat's cursor says nothing
  about them. A topic has a cursor of its own (Thread.readPosition), which counts only when it is seen moving from
  behind the waiting message to past it. A topic already read when first looked at, or one the server gives no cursor
  for, yields no such evidence; every other sign still applies there.

A look that fails holds the request and is repeated. While Feishu does not say what the owner wrote or, for a first
answer, how far they read, nothing is handed over: overdue for too long, the request is dropped, and the message stays
unread in Feishu and in the inbox, which beats answering over the owner. Reactions and edits that cannot be read hold it
back for a few tries only, and a topic's cursor never does.

State is kept in SQLite, so a restart goes on where it stopped; what is long overdue by then is dropped as well."""
import json
import threading
import time
from contextlib import contextmanager
from dataclasses import asdict, dataclass, field

DELAY_MOST = 7200
COOLDOWN_SECONDS = 1800
COOLDOWN_MOST = 86400
DEBOUNCE_MOST = 300
IDLE_HOURS = 24
QUESTION_CHARS = 2000

# How often the signs that are not pushed are read: while a request waits or is being answered, while a hosted
# conversation is active, and once it went quiet.
POLL_SECONDS = 30
HOSTED_POLL_SECONDS = 60
QUIET_POLL_SECONDS = 300
QUIET_AFTER_SECONDS = 900
PROBE_TRIES = 3  # looks at reactions and edits that may fail before a request goes out without them
# While a request is being answered the visitor's next one stays here this long, unless the answer comes first. After that
# the hub decides: it says busy for as long as the first one is still running, and the request comes back here. The hub
# gives a turn up after ASKED_SECONDS.
BUSY_SECONDS = 60
ASKED_SECONDS = 1800
# A request that could have been handed over this long ago is dropped: an answer that late only confuses.
OVERDUE_SECONDS = 900
# A visitor who keeps typing pushes the handover back by one debounce per message, this many in all.
STRETCH = 4
PENDING_MOST = 20
WATCHED_MOST = 10
EARLIER_MOST = 3
MISSED_MOST = 200  # main-stream positions looked up at once, the newest, in requests of HISTORY_PAGE
HISTORY_PAGE = 50
TOPIC_PAGE = 50
REACTIONS_MOST = 50

# The hub's ref for the one-time "the owner is checking" placeholder (larkxdm/hostlogic.go). It is not an answer.
HOLD_NOTICE_REF = "larkxdm-hold:"

# What showed the owner, as the log puts it.
WROTE = "wrote a message"
READ = "read the waiting message"
REACTED = "reacted to a message"
CHANGED = "edited or recalled an answer"


def bounded(value, default, most):
    """A whole number from the settings, within 0 and most; anything that is not a number is the default."""
    if isinstance(value, bool) or not isinstance(value, (int, float)) or value != value:
        return default
    return int(max(0, min(value, most)))


def topic_of(m):
    """The topic a message was written in, "" for the main stream. A quote in the main stream is not a topic."""
    root = str(m.get("root") or "")
    return root if m.get("in_topic") and root not in ("", "0") else ""


def merge(entries, limit):
    """One request out of a visitor's waiting messages: (its id, the hub message). It goes out as the newest one that
    called the assistant explicitly, or else the newest, and carries the text of the others in order, the oldest left
    out first when all of it would exceed what the hub accepts for one question."""
    carrier = ([e for e in entries if e["trigger"] != "plain"] or entries)[-1]
    kept, room = {carrier["id"]}, limit - len(carrier["request"])
    for e in reversed(entries):
        if e is carrier or not e["request"]:
            continue
        room -= len(e["request"]) + 1
        if room < 0:
            break
        kept.add(e["id"])
    message = dict(carrier["message"])
    texts = [e["request"] for e in entries if e["id"] in kept and e["request"]]
    if texts:
        message["text"] = "\n".join(texts)
    return carrier["id"], message


@dataclass
class Visitor:
    since: float = 0.0  # Feishu's time of the first message of this exchange
    pending: list = field(default_factory=list)  # waiting messages: id, position, trigger, request, message
    opened: float = 0.0  # when the first and the newest pending message came in
    last: float = 0.0
    ready_at: float = 0.0  # when pending could first have been handed over
    batch: list = field(default_factory=list)  # being handed over, the hub's receipt still missing
    asked: dict = field(default_factory=dict)  # requests handed over and not answered yet -> when
    drafts: dict = field(default_factory=dict)  # requests whose draft waits for the owner's approval -> since when
    hosted_at: float = 0.0  # the newest AI answer, 0 while not hosted
    active_at: float = 0.0
    seen: list = field(default_factory=list)  # the visitor's newest message ids
    answers: dict = field(default_factory=dict)  # AI answer id -> its edit mark when first read back, None before
    earlier: dict = field(default_factory=dict)  # AI answers before this exchange -> how first found, None before

    @property
    def engaged(self):
        return bool(self.pending or self.asked or self.drafts or self.hosted_at)

    def watched(self):
        return [*self.seen, *self.answers]


class Conversation:
    def __init__(self, chat, topic):
        self.chat, self.topic = chat, topic
        self.visitors = {}
        self.cooldown_until = 0.0
        self.epoch = 0  # moves when the owner takes over, so work begun before that is recognized
        self.sending = 0  # messages of ours on their way out just now
        self.sends = 0  # moves when one sets out and when it is out
        self.sent = {}  # ids of our newest ones -> [when it was out, its position once known]
        self.floor = 0  # the main-stream position up to which every message was seen, 0 before the first request
        self.next_probe = 0.0
        self.retry_at = 0.0
        self.misses = 0
        # The topic's last position while its cursor was behind it; 0 = the cursor cannot tell; None = not read yet.
        self.thread_mark = None

    def watched(self):
        return [i for v in self.visitors.values() for i in v.watched()]

    def earlier(self):
        return {i: found for v in self.visitors.values() for i, found in v.earlier.items()}

    def since(self):
        return min((v.since for v in self.visitors.values()), default=0.0)

    def state(self):
        if not self.visitors and not self.cooldown_until:
            return None
        return {"cooldown_until": self.cooldown_until, "sent": self.sent, "floor": self.floor,
                "thread_mark": self.thread_mark, "visitors": {s: asdict(v) for s, v in self.visitors.items()}}

    def load(self, state):
        self.cooldown_until, self.sent, self.floor = state["cooldown_until"], state["sent"], state["floor"]
        self.thread_mark = state["thread_mark"]
        self.visitors = {s: Visitor(**v) for s, v in state["visitors"].items()}


@dataclass
class Probe:
    """One conversation as it was when the look at Feishu began, and what came of it."""
    conv: Conversation
    epoch: int
    sends: int
    since: float
    watched: list
    answers: dict
    earlier: dict
    waiting: dict  # message id -> position, of messages waiting for a first answer
    waiting_since: float
    pending: list
    ready: bool  # a request would go out after this look
    floor: int
    sent: dict
    ready_senders: frozenset = field(default_factory=frozenset)
    account: str = ""
    generation: object = None
    owner: str = ""  # what showed the owner
    owner_at: float = 0.0
    recalled: set = field(default_factory=set)
    marks: dict = field(default_factory=dict)  # what answers and earlier were found with
    thread: tuple = None
    placed: dict = field(default_factory=dict)  # positions found for our own messages
    checked: int = 0  # the main-stream position everything was seen up to
    blind: bool = False  # what the owner wrote, or how far they read, could not be checked
    unsure: bool = False  # the read position moved, maybe through us
    failed: bool = False  # some other sign could not be checked


class GuestPace:
    def __init__(self, host, delay, cooldown=COOLDOWN_SECONDS, debounce=0, idle_hours=IDLE_HOURS,
                 question_chars=QUESTION_CHARS, clock=time.time):
        self.host = host
        self.delay, self.cooldown, self.debounce = delay, cooldown, debounce
        self.idle_seconds = idle_hours * 3600
        self.question_chars = question_chars
        self._clock = clock
        self._account = ""
        self._generation = None
        self._convs = {}
        self._yielded = {}  # request ids taken over, newest last
        self._failure = ""  # what the last look could not read
        self._stirred = False  # something changed since the last tick began
        self._closed = False
        # Never held across a call to Feishu or the hub.
        self._changed = threading.Condition(threading.RLock())

    # Coming in

    def _conv(self, chat, topic, now):
        conv = self._convs.get((chat, topic))
        if conv is not None:
            self._expire(conv, now)
        return self._convs.setdefault((chat, topic), conv or Conversation(chat, topic))

    def offer(self, m, trigger, request, message, *, account=None, generation=None):
        """A visitor's admitted request: message is what the hub would get if it were handed over alone."""
        now, sender = self._clock(), str(m["sender"])
        with self._changed:
            if self._closed:
                return
            if account is not None and self._account and account != self._account:
                return
            if generation is not None and self._generation is not None and generation != self._generation:
                return
            conv = self._conv(m["chat"], topic_of(m), now)
            if conv.cooldown_until:
                self.host._log("guest request left to the owner, who took this conversation over")
                return
            v = conv.visitors.setdefault(sender, Visitor())
            if m["id"] in v.seen:
                return
            if not v.engaged:
                v.since = float(m.get("at") or now)
                v.earlier = dict.fromkeys(self._last_answers(conv))
            conv.floor = conv.floor or max(0, int(m.get("position") or 0))
            if not v.pending:
                v.opened = now
                conv.next_probe = now
                if not v.batch:
                    v.ready_at = 0.0
            v.last = v.active_at = now
            v.pending = [*v.pending, {"id": m["id"], "position": int(m.get("position") or 0), "trigger": trigger,
                                      "request": request, "message": message}][-PENDING_MOST:]
            v.seen = [*v.seen, m["id"]][-max(WATCHED_MOST, len(v.pending)):]
            self._save(conv, now)
            self.wake()

    def observe(self, m, mine, fresh):
        """Every message the connector gets, live or fetched, new or an update of one it has."""
        with self._changed:
            near = [c for c in self._convs.values() if c.chat == m.get("chat")]
        if not near:
            return
        gone = bool(m.get("recalled") or m.get("deleted"))
        spoke = mine and fresh and m.get("type") != "SYSTEM" and not self.host._is_outgoing(m)
        now = self._clock()
        with self._changed:
            for conv in near:
                if self._convs.get((conv.chat, conv.topic)) is not conv:
                    continue
                if spoke and self._concerns(conv.topic, [*conv.watched(), *conv.earlier()], conv.since(), m):
                    self._owner_seen(conv, WROTE, now, float(m.get("at") or now))
                elif not fresh and any(self._changed_answer(v, m, gone) for v in conv.visitors.values()):
                    self._owner_seen(conv, CHANGED, now)
                elif gone:
                    self._withdraw(conv, {m["id"]}, now)

    @contextmanager
    def sending(self, request):
        """Around anything the program sends in answer to request; gives a function to report the message id to. Our own
        message may move the read position before its id or position is known here, so a look that overlaps with this is
        no evidence that the owner read anything."""
        with self._changed:
            conv = self._convs.get((request["chat"], topic_of(request))) or Conversation("", "")
            conv.sending, conv.sends = conv.sending + 1, conv.sends + 1

        def out(message_id):
            with self._changed:
                conv.sent = dict([*conv.sent.items(), (str(message_id), [self._clock(), 0])][-WATCHED_MOST:])
        try:
            yield out
        finally:
            with self._changed:
                conv.sending, conv.sends = conv.sending - 1, conv.sends + 1
                conv.thread_mark = None

    def answered(self, request, message_id):
        """An AI answer to request (its stored row) was really sent, as message_id."""
        now = self._clock()
        with self._changed:
            conv = self._conv(request["chat"], topic_of(request), now)
            if conv.cooldown_until:
                return  # a draft the owner approved while taking part: the conversation stays theirs
            v = conv.visitors.setdefault(request["sender"], Visitor())
            if not v.engaged:
                v.since = float(request.get("at") or now)
            conv.floor = conv.floor or max(0, int(request.get("position") or 0))
            v.asked.pop(request["id"], None)
            v.drafts.pop(request["id"], None)
            self._received(v, request["id"])
            v.hosted_at = v.active_at = now
            v.earlier = {}
            v.answers = dict([*v.answers.items(), (str(message_id), None)][-WATCHED_MOST:])
            if request["id"] not in v.seen:
                v.seen = [*v.seen, request["id"]][-WATCHED_MOST:]
            conv.next_probe, conv.retry_at = now, 0.0
            self._save(conv, now)
            self.wake()

    def held(self, request):
        """The draft for request waits for the owner's decision: the hub is done with the turn."""
        now = self._clock()
        with self._changed:
            conv = self._convs.get((request["chat"], topic_of(request)))
            v = conv.visitors.get(request["sender"]) if conv else None
            if v is not None and v.asked.pop(request["id"], None):
                v.drafts[request["id"]] = now
                self._received(v, request["id"])
                self._save(conv, now)
                self.wake()

    @staticmethod
    def _received(v, request_id):
        """The hub has request_id: its messages need not be kept. Another request may be on its way there meanwhile."""
        if any(e["id"] == request_id for e in v.batch):
            v.batch = []

    def yielded(self, request_id):
        """Whether the owner took the conversation over after this request went to the hub."""
        with self._changed:
            if request_id in self._yielded:
                return True
        row = self.host.store.guest_request(request_id)
        return bool(row and row["yielded"])

    def _last_answers(self, conv):
        """The ids of the newest AI answers already in conv."""
        rows = [m for m in self.host.store.own_messages(conv.chat, 50) if topic_of(m) == conv.topic]
        return [m["id"] for m in rows if self._ours(m)][:EARLIER_MOST]

    def _ours(self, m):
        """Whether an own message read back was the program's. Unlike for a pushed one, no awaited copy is used up."""
        return self.host._is_outgoing(m, pushed=False)

    # The rules

    def _due(self, v):
        base = v.opened + (0 if v.hosted_at else self.delay)
        return max(base, min(v.last + self.debounce, base + STRETCH * self.debounce))

    def _open_at(self, v):
        """When v's waiting messages may go to the hub."""
        return max(self._due(v), max(v.asked.values(), default=-BUSY_SECONDS) + BUSY_SECONDS)

    def _ready(self, v, now):
        return bool(v.pending) and not v.batch and now >= self._open_at(v)

    @staticmethod
    def _concerns(topic, watched, since, m):
        """Whether the owner's own message m belongs to a conversation: written in it, or in a topic opened under one
        of its messages, and not before the exchange began."""
        links = {str(m.get("root") or ""), str(m.get("parent") or "")} - {"", "0"}
        return (topic == topic_of(m) or bool(links.intersection(watched))) and float(m.get("at") or 0) >= since

    @staticmethod
    def _changed_answer(v, m, gone):
        """Whether m, an update pushed for a message already kept, edits or recalls an AI answer. What an answer carries
        untouched is learned from fetching it, never from a push: the two may not fill in the same fields."""
        first, mark = v.answers.get(m["id"]), m.get("edit_mark")
        return m["id"] in v.answers and (gone or bool(mark and first is not None and mark != first))

    def _owner_seen(self, conv, sign, now, at=None):
        """The owner is here: drop what waits, disown what is being written, and stay quiet for the cooldown."""
        if conv.visitors:
            self.host._log("guest answers paused: the owner " + sign)
        self._disown(conv)
        conv.visitors = {}
        conv.epoch += 1
        conv.thread_mark, conv.misses, conv.retry_at, conv.floor = None, 0, 0.0, 0
        conv.cooldown_until = max(conv.cooldown_until, min(now, at or now) + self.cooldown)
        self._expire(conv, now)
        self._save(conv, now)

    def _disown(self, conv):
        """No answer still being written in conv is sent any more."""
        for v in conv.visitors.values():
            for ident in v.asked:
                self._yielded[ident] = True
                self.host.store.mark_guest_yielded(ident)
        while len(self._yielded) > 1000:
            del self._yielded[next(iter(self._yielded))]

    def _withdraw(self, conv, ids, now):
        """The visitor took messages back before they were handed over."""
        for v in conv.visitors.values():
            v.pending = [e for e in v.pending if e["id"] not in ids]
        self._expire(conv, now)
        self._save(conv, now)

    def _expire(self, conv, now):
        if conv.cooldown_until <= now:
            conv.cooldown_until = 0.0
        for sender, v in list(conv.visitors.items()):
            if v.hosted_at and now - max(v.hosted_at, v.active_at) >= self.idle_seconds:
                v.hosted_at, v.answers, v.seen = 0.0, {}, [e["id"] for e in v.pending]
            if v.asked:
                v.asked = {i: at for i, at in v.asked.items() if now - at < ASKED_SECONDS}
                v.batch = v.batch if v.asked else []
            v.drafts = {i: at for i, at in v.drafts.items() if now - at < self.idle_seconds}
            if not v.engaged:
                del conv.visitors[sender]
        if not any(v.pending and not v.hosted_at for v in conv.visitors.values()):
            conv.thread_mark = None
        if not conv.visitors and not conv.cooldown_until:
            self._convs.pop((conv.chat, conv.topic), None)

    def _save(self, conv, now):
        self.host.store.save_guest_pace(self._account, conv.chat, conv.topic, conv.state(), now)

    # Going out

    def tick(self):
        """Does everything due now and returns the seconds until something is again, or None when nothing waits."""
        now = self._clock()
        with self._changed:
            self._stirred = False
            for conv in list(self._convs.values()):
                before = conv.state()
                self._expire(conv, now)
                self._drop_overdue(conv, now)
                if conv.state() != before:
                    self._save(conv, now)
            watching = self.host.guest_watch_ready()
            probes = [self._probe(c, now) for c in self._convs.values() if self._wants_probe(c, now)] if watching else []
        if probes:
            self._look(probes)
            now = self._clock()
            with self._changed:
                launches = [launch for p in probes for launch in self._settle(p, now)]
            for launch in launches:
                threading.Thread(target=self._hand_over, args=launch, name="larkx-guest", daemon=True).start()
        with self._changed:
            return self._next(self._clock(), watching)

    def _drop_overdue(self, conv, now):
        for v in list(conv.visitors.values()):
            if not self._ready(v, now):
                continue
            v.ready_at = v.ready_at or now
            if now - v.ready_at >= OVERDUE_SECONDS:
                self._drop(conv, v, now)

    def _drop(self, conv, v, now):
        self.host._log("guest request dropped: it could not be handed over in time")
        v.pending = []
        self._expire(conv, now)

    def _wants_probe(self, conv, now):
        if not conv.visitors:
            return False
        return conv.next_probe <= now or (conv.retry_at <= now and any(
            self._ready(v, now) for v in conv.visitors.values()))

    def _next(self, now, watching):
        times = []
        for conv in self._convs.values():
            if conv.visitors:
                times.append(conv.next_probe)
            times.extend(max(self._open_at(v), conv.retry_at) for v in conv.visitors.values()
                         if v.pending and not v.batch)
        if not times:
            return None
        return max(0.0 if watching else POLL_SECONDS, min(times) - now)

    def _probe(self, conv, now):
        visitors = list(conv.visitors.values())
        cold = [v for v in visitors if v.pending and not v.hosted_at]
        ready_senders = frozenset(s for s, v in conv.visitors.items() if self._ready(v, now))
        return Probe(conv, conv.epoch, conv.sends, conv.since(), conv.watched(),
                     {i: mark for v in visitors for i, mark in v.answers.items()}, conv.earlier(),
                     {e["id"]: e["position"] for v in cold for e in v.pending}, min((v.opened for v in cold), default=0),
                     [e["id"] for v in visitors for e in v.pending], bool(ready_senders),
                     conv.floor, {i: list(known) for i, known in conv.sent.items()},
                     ready_senders=ready_senders, account=self._account, generation=self._generation)

    def _settle(self, p, now):
        """Applies what a look found, and takes the requests that may go to the hub now."""
        conv = p.conv
        if (self._convs.get((conv.chat, conv.topic)) is not conv or conv.epoch != p.epoch
                or self._account != p.account or self._generation != p.generation):
            return []
        if p.recalled:
            self._withdraw(conv, p.recalled, now)
        if not p.owner and p.thread and p.waiting:
            read, last = p.thread
            if conv.thread_mark is None:
                conv.thread_mark = last if read < last else 0
            elif conv.thread_mark and read >= conv.thread_mark:
                p.owner = READ
        if p.owner == READ and (conv.sending or conv.sends != p.sends):
            p.owner, p.unsure = "", True
        if p.owner:
            self._owner_seen(conv, p.owner, now, p.owner_at or None)
            return []
        conv.floor = max(conv.floor, p.checked)
        for ident, position in p.placed.items():
            if ident in conv.sent:
                conv.sent[ident][1] = position
        for v in conv.visitors.values():
            for found in (v.answers, v.earlier):
                found.update((i, mark) for i, mark in p.marks.items() if i in found and found[i] is None)
        # A request that came due during the look waits for one of its own.
        ready = [(s, v) for s, v in conv.visitors.items() if s in p.ready_senders and self._ready(v, now)]
        launches = []
        if ready and (p.blind or p.failed and conv.misses + 1 < PROBE_TRIES):
            conv.misses, conv.retry_at = conv.misses + 1, now + POLL_SECONDS
        elif ready:
            conv.misses, conv.retry_at = 0, now + POLL_SECONDS if p.unsure else 0.0
            for sender, v in ready:
                if p.unsure and not v.hosted_at:
                    continue
                ident, message = merge(v.pending, self.question_chars)
                v.batch, v.pending = v.pending, []
                v.asked[ident] = now
                launches.append((conv, conv.epoch, sender, ident, message, p.account, p.generation))
        self._expire(conv, now)
        conv.next_probe = now + self._interval(conv, now)
        self._save(conv, now)
        return launches

    def _interval(self, conv, now):
        if any(v.pending or v.asked for v in conv.visitors.values()):
            return POLL_SECONDS
        quiet = now - max((v.active_at for v in conv.visitors.values()), default=now)
        return HOSTED_POLL_SECONDS if quiet < QUIET_AFTER_SECONDS else QUIET_POLL_SECONDS

    def _requeue(self, v, ident):
        """Puts a request the hub did not take back in front of whatever came in since, due at once."""
        v.opened = v.asked.pop(ident) - self.delay
        v.pending, v.batch = [*v.batch, *v.pending][-PENDING_MOST:], []

    def _hand_over(self, conv, epoch, sender, ident, message, account=None, generation=None):
        try:
            taken = False
            try:
                if account is None or self.host._generation_active(generation, account):
                    row = self.host.store.message(ident)
                    taken = row is not None and self.host._hand_over_guest(
                        row, message, paced=True, generation=generation, account=account,
                    )
            except Exception as e:
                self.host._log("handing a paced guest request over failed: %s" % type(e).__name__)
            now = self._clock()
            with self._changed:
                if self._convs.get((conv.chat, conv.topic)) is not conv or conv.epoch != epoch:
                    # Taken over during the call, maybe before the request had a row to mark.
                    if ident in self._yielded:
                        self.host.store.mark_guest_yielded(ident)
                    return
                v = conv.visitors.get(sender)
                if v is None or ident not in v.asked:
                    return  # answered already
                if taken is None:
                    self._requeue(v, ident)
                    conv.retry_at = now + POLL_SECONDS
                else:
                    v.batch, v.ready_at = [], 0.0
                    if not taken:
                        del v.asked[ident]
                self._expire(conv, now)
                self._save(conv, now)
                self.wake()
        except Exception as e:  # the store is closed: the next run finds the request where it was kept
            self.host._log("keeping a guest request's state failed: %s" % type(e).__name__)

    # Looking for the owner

    def _look(self, probes):
        """Fills the probes in, in as few requests as possible. Nothing is locked meanwhile."""
        errors = []

        def ask(name, args, concerned, blind=False, **kwargs):
            fn = getattr(self.host.backend, name, None)
            if fn is None:
                return {}
            try:
                return fn(*args, **kwargs) or {}
            except Exception as e:
                errors.append("%s %s" % (name, type(e).__name__))
                for p in concerned:
                    p.blind, p.failed = p.blind or blind, True
                return {}

        def wrote(p, messages):
            """Takes what is known of the account's own messages into account."""
            for m in messages:
                if self._ours(m):
                    if m["id"] in p.sent and m["position"] > 0:
                        p.placed[m["id"]] = m["position"]
                elif self._concerns(p.conv.topic, [*p.watched, *p.earlier], p.since, m):
                    p.owner, p.owner_at = WROTE, float(m["at"])

        def own(messages):
            return [m for m in messages if m.get("sender") == self._account and m.get("type") != "SYSTEM"]

        for p in probes:
            wrote(p, self.host.store.own_messages_since(p.conv.chat, p.since))
        probes = [p for p in probes if not p.owner]

        main = [p for p in probes if not p.conv.topic]
        if main:
            cursors = ask("chat_cursors", ([p.conv.chat for p in main],), main, blind=True)
            for p in main:
                if p.conv.chat not in cursors:
                    p.blind = p.blind or hasattr(self.host.backend, "chat_cursors")
                    continue
                read, last = cursors[p.conv.chat]
                missed = self._missed(p, last)
                for offset in range(0, len(missed), HISTORY_PAGE):
                    page = missed[offset:offset + HISTORY_PAGE]
                    wrote(p, own(ask("history", (p.conv.chat, page), (p,), blind=True)))
                if not p.blind:
                    p.checked = last
                if not p.owner and p.waiting and self._cursor_passed(p, read):
                    p.owner = READ
        for p in probes:
            if p.conv.topic and p.ready:
                page = ask("thread_messages", (p.conv.chat, p.conv.topic), (p,), blind=True, limit=TOPIC_PAGE)
                wrote(p, own(page.get("messages") or ()))
        probes = [p for p in probes if not p.owner]
        # A topic's cursor is a bonus (see above): not getting it never holds a request back.
        topics = [p for p in probes if p.waiting and p.conv.topic]
        if topics:
            cursors = ask("thread_cursors", ([p.conv.topic for p in topics],), ())
            for p in topics:
                p.thread = cursors.get(p.conv.topic)

        probes = [p for p in probes if not p.owner]
        ids = list(dict.fromkeys(i for p in probes for i in (*p.watched, *p.earlier)))
        reacted = {}
        for offset in range(0, len(ids), REACTIONS_MOST):
            chunk = ids[offset:offset + REACTIONS_MOST]
            reacted.update(ask("owner_reactions", (chunk,), [p for p in probes if set(chunk).intersection(p.watched)]))
        for p in probes:
            if any(self._by_owner(i, reacted.get(i)) for i in p.watched):
                p.owner = REACTED
                continue
            wanted = [*p.answers, *p.pending, *p.earlier]
            for m in ask("messages_by_ids", (p.conv.chat, wanted), (p,)) if wanted else ():
                ident, gone = m.get("id"), bool(m.get("recalled") or m.get("deleted"))
                if ident in p.answers:
                    mark = str(m.get("edit_mark") or "")
                    if gone or p.answers[ident] not in (None, mark):
                        p.owner = CHANGED
                    p.marks[ident] = mark
                elif ident in p.earlier:
                    if ident in reacted:
                        found = [gone, str(m.get("edit_mark") or ""), self._by_owner(ident, reacted[ident])]
                        first = p.earlier[ident] or found
                        if found != first:
                            p.owner = CHANGED if found[:2] != first[:2] else REACTED
                        p.marks[ident] = found
                elif gone:
                    p.recalled.add(ident)
        failure = ", ".join(sorted(set(errors)))
        if failure and not self._failure:
            self.host._log("looking for the owner before a guest answer failed: " + failure)
        self._failure = failure

    def _missed(self, p, last):
        """The main-stream positions since the exchange began that no message was kept for, up to the chat's last."""
        first = max(p.floor or last, last - MISSED_MOST) + 1
        have = self.host.store.cached_positions(p.conv.chat, first, last)
        return [position for position in range(first, last + 1) if position not in have]

    @staticmethod
    def _cursor_passed(p, cursor):
        first = min((position for position in p.waiting.values() if position > 0), default=0)
        if not first or cursor < first:
            return False
        # Only what went out after the visitor's message can have carried the cursor past it.
        ours = [p.placed.get(i) or position for i, (at, position) in p.sent.items() if at >= p.waiting_since]
        return 0 not in ours and cursor > max(ours, default=0)

    def _by_owner(self, ident, keys):
        """The account's reactions on a message that are the owner's: larkx's own automatic one is not."""
        raw = [k for k in (keys or ()) if isinstance(k, str) and k]
        if not raw:
            return []
        ignored = set()
        marker = self.host._guest_markers.get(ident)
        if isinstance(marker, str) and marker:
            ignored.add(marker.casefold())
        auto = self.host.store.send_result("auto-react:" + ident)
        auto_key = self.host.auto_react_emoji if auto == "" else auto
        if isinstance(auto_key, str) and auto_key:
            ignored.add(auto_key.casefold())
        return sorted({k for k in raw if k.casefold() not in ignored})

    # Running

    def resume(self, account, generation=None):
        """Picks up what an earlier run kept for account. Another account's conversations are forgotten."""
        now = self._clock()
        with self._changed:
            self._account, self._generation, self._convs = account, generation, {}
            self.host.store.clear_guest_pace(account)
            for row in self.host.store.guest_pace(account):
                conv = Conversation(row["chat"], row["topic"])
                try:
                    conv.load(json.loads(row["state"]))
                except (KeyError, TypeError, ValueError):
                    self.host.store.save_guest_pace(account, conv.chat, conv.topic, None, now)
                    continue
                for v in list(conv.visitors.values()):
                    last = next(reversed(v.asked), None)
                    if v.batch and last and self.host.store.guest_request(last) is None:
                        # Stopped before the hub's receipt. The same request goes out again; the hub keeps each id once,
                        # and without a receipt no answer to the first copy could have been sent.
                        self._requeue(v, last)
                    v.batch, v.ready_at = [], 0.0
                    if v.pending and now - self._open_at(v) >= OVERDUE_SECONDS:
                        self._drop(conv, v, now)
                self._convs[(conv.chat, conv.topic)] = conv
                self._expire(conv, now)
                self._save(conv, now)
            self.wake()

    def forget(self):
        """Signed out: nothing waits any more, and nothing still being written is sent after signing in again."""
        with self._changed:
            for conv in self._convs.values():
                self._disown(conv)
            self._account = ""
            self._generation = None
            self._convs = {}
            self.host.store.clear_guest_pace()

    def wake(self):
        with self._changed:
            self._stirred = True
            self._changed.notify_all()

    def run(self):
        """The one thread that waits for all conversations, until close."""
        while True:
            with self._changed:
                if self._closed:
                    return
            try:
                wait = self.tick()
            except Exception as e:
                self.host._log("pacing guest answers failed: %s" % type(e).__name__)
                wait = POLL_SECONDS
            with self._changed:
                if self._closed:
                    return
                if not self._stirred:
                    self._changed.wait(wait)

    def close(self):
        with self._changed:
            self._closed = True
            self._changed.notify_all()
