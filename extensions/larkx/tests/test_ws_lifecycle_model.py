"""Bounded seeded state-machine model tests for the long-connection WebSocket lifecycle in real.py.

Stdlib only. Drives the real RealBackend.listen / _run / _receive_ws against scripted WebSocket, client and
heartbeat behaviours with a virtual clock, exploring deterministic seed-indexed interleavings of stop, disconnect,
bad frames, heartbeat outcomes, AuthExpired and reconnect backoff, and checks lifecycle invariants after each run.
"""
import asyncio
import contextlib
import io
import os
import random
import sys
import types
import unittest
from unittest import mock

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "src"))
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

from test_ws_receive import (  # noqa: E402
    FakeAuthExpired, _backend, _batch_copy, _fake_modules, _field_bytes, _field_varint,
    _frame, _message_raw, _packet, _push_request, _text_content,
)

from larkx_persona import real  # noqa: E402


class FakeClock:
    def __init__(self):
        self.now = 1000.0

    def time(self):
        return self.now

    def advance(self, seconds):
        self.now += float(seconds)


class FakeTimeModule:
    def __init__(self, clock):
        self._clock = clock

    def time(self):
        return self._clock.now


class ScriptedStop:
    """A threading.Event stand-in: wait() records the backoff timeout and advances virtual time instead of sleeping."""

    def __init__(self, clock, max_reconnects):
        self._clock = clock
        self._set = False
        self._max = max_reconnects
        self.reconnects = 0
        self.slept = []
        self.wait_calls = []

    def is_set(self):
        return self._set

    def set(self):
        self._set = True

    def wait(self, timeout):
        self.wait_calls.append(timeout)
        if self._set:
            return True
        self.slept.append(timeout)
        self._clock.advance(timeout)
        self.reconnects += 1
        if self.reconnects >= self._max:
            self._set = True
        return self._set


class TaskTracker:
    """Wraps the asyncio surface real.py sees, recording every task it spawns and any task left pending after a run."""

    def __init__(self, real_asyncio, stop, max_polls=80):
        self._real = real_asyncio
        self._stop = stop
        self._max_polls = max_polls
        self.tasks = []
        self.run_reports = []
        self.forced_stop = False
        tracker = self

        class Proxy:
            CancelledError = real_asyncio.CancelledError
            FIRST_COMPLETED = real_asyncio.FIRST_COMPLETED

            def create_task(self, coro, *args, **kwargs):
                task = real_asyncio.create_task(coro, *args, **kwargs)
                tracker.tasks.append(task)
                return task

            def ensure_future(self, coro, *args, **kwargs):
                task = real_asyncio.ensure_future(coro, *args, **kwargs)
                tracker.tasks.append(task)
                return task

            def wait(self, futures, **kwargs):
                return real_asyncio.wait(futures, **kwargs)

            async def sleep(self, delay, *args, **kwargs):
                report = tracker.run_reports[-1]
                report["polls"] += 1
                if report["polls"] > tracker._max_polls:
                    tracker.forced_stop = True
                    tracker._stop.set()
                return await real_asyncio.sleep(0)

            def run(self, coro, *args, **kwargs):
                return tracker.run(coro)

            async def to_thread(self, fn, *args, **kwargs):
                return fn(*args, **kwargs)

        self.proxy = Proxy()

    def run(self, coro):
        start = len(self.tasks)
        report = {"polls": 0, "leaks": [], "tasks": 0, "error": None}
        self.run_reports.append(report)

        async def wrapper():
            try:
                await coro
            finally:
                owned = self.tasks[start:]
                report["tasks"] = len(owned)
                pending = [task for task in owned if not task.done()]
                report["leaks"] = list(pending)
                for task in pending:
                    task.cancel()
                if pending:
                    await self._real.gather(*pending, return_exceptions=True)

        try:
            return self._real.run(wrapper())
        except BaseException as error:
            report["error"] = error
            raise


class ScriptedWebSocket:
    def __init__(self, script, clock, stop, client):
        self.script = script
        self.clock = clock
        self.stop = stop
        self.client = client
        self.last_spec = {}
        self.exited = False
        self._index = 0

    async def __aenter__(self):
        self.client.ws = self
        mode = self.script.get("connect", "ok")
        if self.script.get("connect_advance"):
            self.clock.advance(self.script["connect_advance"])
        if mode == "stop":
            self.stop.set()
        elif mode == "error":
            raise ConnectionError("SECRET_CONNECT_FAILED")
        elif mode == "auth_error":
            raise FakeAuthExpired("connect expired")
        elif mode == "stop_error":
            self.stop.set()
            raise ConnectionError("SECRET_CONNECT_STOP_FAILED")
        return self

    async def __aexit__(self, *exc):
        self.exited = True
        return False

    def __aiter__(self):
        return self

    async def __anext__(self):
        for _ in range(int(self.script.get("ws_yield", 0))):
            await asyncio.sleep(0)
        frames = self.script.get("frames") or []
        if self._index < len(frames):
            spec = frames[self._index]
            self._index += 1
            self.last_spec = spec
            if spec.get("clock_advance"):
                self.clock.advance(spec["clock_advance"])
            for _ in range(int(spec.get("yield_ticks", 0))):
                await asyncio.sleep(0)
            if spec.get("stop_before_yield"):
                self.stop.set()
            return build_frame(spec)
        mode = self.script.get("end_mode", "end")
        if self.script.get("end_advance"):
            self.clock.advance(self.script["end_advance"])
        for _ in range(int(self.script.get("end_yield", 0))):
            await asyncio.sleep(0)
        if mode == "end":
            raise StopAsyncIteration
        if mode == "error":
            raise ConnectionError("SECRET_WS_DROP")
        if mode == "auth_error":
            raise FakeAuthExpired("stream expired")
        if mode == "stop_hang":
            self.stop.set()
            await asyncio.Event().wait()
        if mode == "stop_then_error":
            self.stop.set()
            raise ConnectionError("SECRET_WS_STOP_DROP")
        if mode == "stop_then_auth":
            self.stop.set()
            raise FakeAuthExpired("stream stop expired")
        if mode == "hang":
            await asyncio.Event().wait()
        raise StopAsyncIteration


def build_frame(spec):
    """Wire bytes for one scripted Frame/Packet, matching test_ws_receive's pure-Python protobuf codec."""
    kind = spec["kind"]
    if kind == "good":
        msg_id = spec["msg_id"]
        secret = spec.get("secret", "ok")
        body = _push_request([("k_" + msg_id, _message_raw(
            msg_id, content=_text_content("hello " + secret), chat_id="c_group_1",
            create_time=1793000000))])
        return _frame(_packet(6, body, sid=spec.get("sid")), spec.get("encoding", ""))
    if kind == "pull":
        inner = _field_bytes(1, "s_pull")
        return _frame(_packet(6000, inner, sid=spec.get("sid")), "")
    if kind == "batch_last":
        raw = _message_raw("201", content=_text_content("last"), chat_id="c_group_1",
                           create_time=1793000002)
        return _frame(_packet(134, _batch_copy([201], raw), sid=spec.get("sid")), "")
    if kind == "batch_pull":
        return _frame(_packet(134, _batch_copy([202]), sid=spec.get("sid")), "")
    if kind == "bad_frame":
        return b"\x0fSECRET_FRAME_BYTES"
    if kind == "bad_packet":
        return _frame(b"\x0fSECRET_PACKET_BYTES", "")
    if kind == "bad_encoding":
        return _frame(b"SECRET_DECODE_BYTES", "br", payload_type="pb")
    if kind == "bad_push_messages":
        return _frame(_packet(6, b"\x0fSECRET_PUSH_BYTES", sid=spec.get("sid")), "")
    if kind == "bad_batch_copy":
        return _frame(_packet(134, b"\x0fSECRET_BATCH_BYTES", sid=spec.get("sid")), "")
    if kind == "json_type":
        return _frame(b'{"type":"pong","secret":"SECRET_JSON_BODY"}',
                      spec.get("encoding", "utf8"), payload_type=spec.get("payload_type", "json"))
    if kind == "json_packet":
        body = _push_request([("json_k", _message_raw(
            "m_json_should_skip", content=_text_content("SECRET_JSON_SHOULD_SKIP"), chat_id="c_group_1",
            create_time=1793000005))])
        return _frame(_packet(6, body, sid=spec.get("sid")), "utf8", payload_type=spec.get("payload_type", "json"))
    if kind == "json_encoding":
        return _frame(b'{"cmd": 6,"secret":"SECRET_JSON_BODY"}', "json")
    raise ValueError("unknown frame kind: %r" % (kind,))


class ScriptedClient:
    def __init__(self, clock, stop):
        self.clock = clock
        self.stop = stop
        self.script = {}
        self.ws = None
        self.api_calls = []
        self.acks = []
        self.connected = 0
        self.heartbeat_runs = 0
        self.heartbeat_stopped = 0
        self.heartbeat_cancelled = 0

    def build_ws_url(self):
        return "wss://example.invalid/ws"

    def is_thread_chat(self, chat):
        return False

    def spec(self):
        return getattr(self.ws, "last_spec", {}) or {}

    def mode(self, key):
        return self.spec().get(key, self.script.get(key, "ok"))

    async def send_ack(self, ws, sid):
        self.acks.append(sid)
        for _ in range(int(self.spec().get("ack_yield", 0))):
            await asyncio.sleep(0)
        mode = self.mode("ack_mode")
        if mode == "stop":
            self.stop.set()
        elif mode == "error":
            raise RuntimeError("SECRET_ACK_FAILURE")
        elif mode == "auth":
            raise FakeAuthExpired("ack expired")

    def api(self, name, payload):
        self.api_calls.append(name)
        mode = self.mode("api_mode")
        if mode == "stop":
            self.stop.set()
        elif mode == "error":
            raise RuntimeError("SECRET_API_FAILURE")
        elif mode == "auth":
            raise FakeAuthExpired("api expired")
        if name == "improto.PullPacketsBySidsRequest":
            sid = "s_pull"
            body = _push_request([("pull_k", _message_raw(
                "m_pulled", content=_text_content("pulled"), chat_id="c_group_1", create_time=1793000003))])
            return {"packets": {sid: {"sid": sid, "cmd": 6, "payload": body}}}
        if name == "messages.PullMessagesByIdsRequest":
            raw = {"id": "201", "type": 4, "fromId": "u_trusted_1", "fromType": 1,
                   "content": _text_content("pulled"), "chatId": "c_group_1", "chatType": 2,
                   "position": 1, "createTime": 1793000004}
            return {"messages": {"201": raw}}
        return {}

    async def heartbeat_loop(self, ws):
        self.heartbeat_runs += 1
        mode = self.script.get("heartbeat", "hang")
        try:
            for _ in range(int(self.script.get("heartbeat_ticks", 0))):
                await asyncio.sleep(0)
            if self.script.get("heartbeat_advance"):
                self.clock.advance(self.script["heartbeat_advance"])
            if mode == "hang":
                await asyncio.Event().wait()
            elif mode == "return":
                return None
            elif mode == "error":
                raise ConnectionError("SECRET_HEARTBEAT_FAILURE")
            elif mode == "auth":
                raise FakeAuthExpired("heartbeat expired")
            elif mode == "stop_and_hang":
                self.stop.set()
                await asyncio.Event().wait()
            elif mode == "stop_and_return":
                self.stop.set()
                return None
            elif mode == "stop_and_error":
                self.stop.set()
                raise ConnectionError("SECRET_HEARTBEAT_STOP_FAILURE")
            elif mode == "stop_and_auth":
                self.stop.set()
                raise FakeAuthExpired("heartbeat stop expired")
        except asyncio.CancelledError:
            self.heartbeat_cancelled += 1
            raise
        finally:
            self.heartbeat_stopped += 1


class ModelRunner:
    def __init__(self, scenario, modules):
        self.scenario = scenario
        self.modules = modules
        self.clock = FakeClock()
        self.stop = ScriptedStop(self.clock, scenario.get("max_reconnects", 1))
        self.client = ScriptedClient(self.clock, self.stop)
        self.tracker = TaskTracker(asyncio, self.stop)
        self.states = []
        self.delivered = []
        self.durations = []
        self.stop_at_down = []
        self.attempt_index = -1
        self.up_times = []
        self.stderr = io.StringIO()
        self.escaped = None
        self.cancelled_error = None

    def on_link(self, state):
        self.states.append(state)
        if state == "up":
            self.attempt_index += 1
            attempts = self.scenario["attempts"]
            self.client.script = attempts[min(self.attempt_index, len(attempts) - 1)]
            self.up_times.append(self.clock.now)
            if self.client.script.get("stop_on_up"):
                self.stop.set()
        elif state == "down":
            self.durations.append(self.clock.now - self.up_times[-1])
            if self.client.script.get("stop_on_down"):
                self.stop.set()
            self.stop_at_down.append(self.stop.is_set())

    def on_message(self, message):
        self.delivered.append(message["id"])
        mode = self.client.mode("deliver_mode")
        if mode == "stop":
            self.stop.set()
        elif mode == "error":
            raise RuntimeError("SECRET_DELIVER_FAILURE")
        elif mode == "auth":
            raise FakeAuthExpired("deliver expired")

    def connect(self, url):
        ws = ScriptedWebSocket(self.client.script, self.clock, self.stop, self.client)
        if self.client.script.get("connect", "ok") in ("ok", "stop"):
            self.client.connected += 1
        return ws

    def run(self):
        backend = _backend()
        backend._clock = self.clock.time
        backend._client = self.client
        if self.scenario.get("stop_before_start"):
            self.stop.set()
        modules = dict(self.modules)
        modules["websockets"] = types.SimpleNamespace(connect=self.connect)
        with mock.patch.dict(sys.modules, modules), \
             mock.patch.object(real, "asyncio", self.tracker.proxy), \
             mock.patch.object(real, "time", FakeTimeModule(self.clock)), \
             contextlib.redirect_stderr(self.stderr):
            try:
                backend.listen(self.on_message, self.on_link, self.stop)
            except asyncio.CancelledError as error:
                self.cancelled_error = error
            except BaseException as error:
                self.escaped = error
        return self

    def check(self, tc, expect_expired, expected_delivered=None):
        tc.assertIsNone(self.escaped, "listen let a BaseException escape: %r" % (self.escaped,))
        tc.assertIsNone(self.cancelled_error, "CancelledError leaked out of listen")
        tc.assertFalse(self.tracker.forced_stop, "lifecycle did not stop within bounded polls")
        reports = self.tracker.run_reports
        for report in reports:
            tc.assertEqual(report["leaks"], [], "asyncio task leaked past its run")
            tc.assertNotIsInstance(report["error"], asyncio.CancelledError)
        tc.assertTrue(all(task.done() for task in self.tracker.tasks), "a tracked task is not done")
        tc.assertEqual(sum(report["tasks"] for report in reports),
                       len(reports) + 2 * self.client.connected,
                       "task accounting mismatch (receive+heartbeat per connection, one runner task per attempt)")
        states = self.states
        tc.assertEqual(len(states) % 2, 0, "on_link must pair up with down/expired: %r" % (states,))
        tc.assertTrue(all(state == "up" for state in states[0::2]), "on_link must start each pair with up: %r" % (states,))
        toggles = states[1::2]
        tc.assertTrue(all(state in ("down", "expired") for state in toggles), "bad on_link state: %r" % (states,))
        if "expired" in toggles:
            tc.assertEqual(toggles[-1], "expired", "state reported after expired: %r" % (states,))
            tc.assertEqual(toggles.count("expired"), 1)
        if expect_expired:
            tc.assertTrue(states and states[-1] == "expired", "AuthExpired must report expired last: %r" % (states,))
            tc.assertFalse(self.stop.is_set(), "expired path must terminate listen without stop")
        else:
            tc.assertNotIn("expired", states, "unexpected expired state: %r" % (states,))
            tc.assertTrue(self.stop.is_set(), "listen returned without stop or expired")
        tc.assertLessEqual(self.client.connected, len(reports))
        wait = 1
        expected_sleeps = []
        for duration, stopped in zip(self.durations, self.stop_at_down):
            if duration > real.STEADY_SECONDS:
                wait = 1
            if not stopped:
                expected_sleeps.append(wait)
                wait = min(wait * 2, real.BACKOFF_MOST)
        tc.assertEqual(self.stop.slept, expected_sleeps, "backoff timeout sequence mismatch")
        output = self.stderr.getvalue()
        for marker in ("SECRET", "u_trusted", "hello ", "pulled"):
            tc.assertNotIn(marker, output, "stderr leaked payload data: %r" % (output,))
        if expected_delivered is not None:
            tc.assertEqual(self.delivered, expected_delivered)
        else:
            tc.assertEqual(len(self.delivered), len(set(self.delivered)), "duplicate delivery: %r" % (self.delivered,))


def sid_for(n):
    return "s%d" % n


def make_reconnect_scenario(rng):
    attempts, expected = [], []
    counter = 0
    total = rng.randint(2, 4)
    for index in range(total):
        if index < total - 1 and rng.random() < 0.35:
            attempts.append({"connect": "error", "connect_advance": rng.choice([0, 1.5, 65.0])})
            continue
        frames = []
        for _ in range(rng.randint(1, 3)):
            counter += 1
            kind = rng.choice(["good", "good", "json_type", "bad_frame", "bad_packet", "json_encoding"])
            spec = {"kind": kind, "sid": sid_for(counter),
                    "clock_advance": rng.choice([0, 2.0, 65.0]), "yield_ticks": rng.randint(0, 2)}
            if kind == "good":
                msg_id = "m%d" % counter
                spec["msg_id"] = msg_id
                expected.append(msg_id)
            elif kind == "json_encoding":
                spec.pop("sid")
            else:
                spec.pop("sid")
                if kind == "json_type":
                    spec["payload_type"] = rng.choice(["json", " JSON ", "Json"])
            frames.append(spec)
        attempts.append({"connect": "ok", "frames": frames, "end_mode": rng.choice(["end", "error"]),
                         "heartbeat": "hang", "end_advance": rng.choice([0, 1.0, 65.0])})
    return {"attempts": attempts, "max_reconnects": len(attempts)}, False, expected


def make_auth_scenario(rng):
    attempts, expected = [], []
    counter = 0
    for _ in range(rng.randint(0, 2)):
        if rng.random() < 0.5:
            attempts.append({"connect": "error", "connect_advance": rng.choice([0, 61.0])})
        else:
            attempts.append({"connect": "ok", "frames": [], "end_mode": rng.choice(["end", "error"]),
                             "heartbeat": "hang"})
    trigger = rng.choice(["connect", "frame_ack", "frame_api", "frame_batch_api", "frame_deliver", "stream", "heartbeat"])
    attempt = {"connect": "ok", "frames": [], "end_mode": "hang", "heartbeat": "hang"}
    if trigger == "connect":
        attempt = {"connect": "auth_error"}
    elif trigger == "frame_ack":
        counter += 1
        attempt["frames"] = [{"kind": "good", "msg_id": "m%d" % counter, "sid": sid_for(counter),
                              "ack_mode": "auth", "clock_advance": rng.choice([0, 61.0])}]
    elif trigger == "frame_api":
        counter += 1
        attempt["frames"] = [{"kind": "pull", "sid": sid_for(counter), "api_mode": "auth"}]
    elif trigger == "frame_batch_api":
        counter += 1
        attempt["frames"] = [{"kind": "batch_pull", "sid": sid_for(counter), "api_mode": "auth"}]
    elif trigger == "frame_deliver":
        counter += 1
        mid = "m%d" % counter
        attempt["frames"] = [{"kind": "good", "msg_id": mid, "sid": sid_for(counter), "deliver_mode": "auth"}]
        expected.append(mid)
    elif trigger == "stream":
        for _ in range(rng.randint(0, 2)):
            counter += 1
            mid = "m%d" % counter
            attempt["frames"].append({"kind": "good", "msg_id": mid, "sid": sid_for(counter),
                                      "clock_advance": rng.choice([0, 1.0])})
            expected.append(mid)
        attempt["end_mode"] = "auth_error"
    else:
        counter += 1
        mid = "m%d" % counter
        attempt["frames"] = [{"kind": "good", "msg_id": mid, "sid": sid_for(counter)}]
        expected.append(mid)
        attempt["heartbeat"] = "auth"
        attempt["heartbeat_ticks"] = rng.randint(1, 3)
    attempts.append(attempt)
    return {"attempts": attempts, "max_reconnects": len(attempts)}, True, expected


def make_stop_scenario(rng, stage=None):
    stage = stage or rng.choice(["before_start", "up", "connect", "frame", "ack", "pull", "deliver",
                                 "heartbeat_hang", "heartbeat_return", "heartbeat_error", "down"])
    attempts, expected = [], []
    counter = 0
    if stage == "before_start":
        return {"attempts": [], "stop_before_start": True, "max_reconnects": 1}, False, []
    for _ in range(rng.randint(0, 2)):
        attempts.append({"connect": "error", "connect_advance": rng.choice([0, 61.0])})
    if stage == "down":
        attempts.append({"connect": "ok", "frames": [], "end_mode": "end", "heartbeat": "hang", "stop_on_down": True})
    elif stage == "up":
        attempts.append({"connect": "ok", "frames": [], "end_mode": "hang", "heartbeat": "hang", "stop_on_up": True})
    elif stage == "connect":
        attempts.append({"connect": "stop", "frames": [], "end_mode": "hang", "heartbeat": "hang"})
    elif stage in ("frame", "ack", "pull", "deliver"):
        frames = []
        for _ in range(rng.randint(1, 2)):
            counter += 1
            mid = "m%d" % counter
            frames.append({"kind": "good", "msg_id": mid, "sid": sid_for(counter),
                           "clock_advance": rng.choice([0, 1.0]), "yield_ticks": rng.randint(0, 1)})
            expected.append(mid)
        counter += 1
        if stage == "frame":
            frames.append({"kind": "good", "msg_id": "m_skipped", "sid": sid_for(counter), "stop_before_yield": True})
        elif stage == "ack":
            frames.append({"kind": "good", "msg_id": "m_stop", "sid": sid_for(counter), "ack_mode": "stop"})
            expected.append("m_stop")
        elif stage == "deliver":
            frames.append({"kind": "good", "msg_id": "m_stop", "sid": sid_for(counter), "deliver_mode": "stop"})
            expected.append("m_stop")
        else:
            frames.append({"kind": "pull", "sid": sid_for(counter), "api_mode": "stop"})
            expected.append("m_pulled")
        attempts.append({"connect": "ok", "frames": frames, "end_mode": "hang", "heartbeat": "hang"})
    else:
        heartbeat = {"heartbeat_hang": "stop_and_hang", "heartbeat_return": "stop_and_return",
                     "heartbeat_error": "stop_and_error"}[stage]
        attempts.append({"connect": "ok", "frames": [], "end_mode": "hang", "heartbeat": heartbeat,
                         "heartbeat_ticks": rng.randint(0, 2)})
    return {"attempts": attempts, "max_reconnects": len(attempts)}, False, expected


BAD_FRAME_SPECS = [
    {"kind": "bad_frame", "clock_advance": 700},
    {"kind": "good", "msg_id": "m_good_1", "sid": "s_g1", "clock_advance": 700},
    {"kind": "json_type", "clock_advance": 700},
    {"kind": "bad_encoding", "clock_advance": 700},
    {"kind": "good", "msg_id": "m_ack_fail", "sid": "s_ack_fail", "ack_mode": "error", "clock_advance": 700},
    {"kind": "good", "msg_id": "m_good_2", "sid": "s_g2", "clock_advance": 700},
    {"kind": "bad_packet", "clock_advance": 700},
    {"kind": "bad_push_messages", "sid": "s_push_fail", "clock_advance": 700},
    {"kind": "pull", "sid": "s_pull_fail", "api_mode": "error", "clock_advance": 700},
    {"kind": "json_encoding", "clock_advance": 700},
    {"kind": "batch_pull", "sid": "s_batch_fail", "api_mode": "error", "clock_advance": 700},
    {"kind": "bad_batch_copy", "sid": "s_batch_parse", "clock_advance": 700},
    {"kind": "batch_last", "sid": "s_last", "clock_advance": 700},
    {"kind": "json_packet", "sid": "s_json_skip", "clock_advance": 700},
    {"kind": "good", "msg_id": "m_good_3", "sid": "s_g3", "clock_advance": 700},
]
BAD_FRAME_DELIVERED = ["m_good_1", "m_good_2", "201", "m_good_3"]
BAD_FRAME_STAGES = {"frame", "packet", "decode", "ack", "push_messages", "push_sid_pull", "batch_copy_pull",
                    "batch_copy"}
BAD_FRAME_ACKS = {"s_g1", "s_ack_fail", "s_g2", "s_push_fail", "s_pull_fail", "s_batch_fail", "s_batch_parse",
                  "s_last", "s_g3"}


def make_bad_frame_scenario(rng):
    specs = [dict(spec) for spec in BAD_FRAME_SPECS]
    for spec in specs:
        spec["yield_ticks"] = rng.randint(0, 2)
    attempt = {"connect": "ok", "frames": specs, "end_mode": rng.choice(["end", "error"]),
               "heartbeat": "hang", "end_yield": rng.randint(0, 2)}
    return {"attempts": [attempt], "max_reconnects": 1}, False, list(BAD_FRAME_DELIVERED)


def make_heartbeat_scenario(rng):
    attempts = []
    total = rng.randint(2, 3)
    for index in range(total):
        heartbeat = rng.choice(["return", "error"])
        end_mode = "hang"
        if index == total - 1 and rng.random() < 0.5:
            heartbeat = "hang"
            end_mode = "error"
        attempts.append({"connect": "ok", "frames": [], "end_mode": end_mode, "heartbeat": heartbeat,
                         "heartbeat_ticks": rng.randint(0, 2),
                         "connect_advance": rng.choice([0, 65.0])})
    return {"attempts": attempts, "max_reconnects": len(attempts)}, False, []


def make_seeded_scenario(seed):
    category = seed % 5
    rng = random.Random(9000 + seed)
    if category == 0:
        return make_reconnect_scenario(rng)
    if category == 1:
        return make_auth_scenario(rng)
    if category == 2:
        return make_stop_scenario(rng)
    if category == 3:
        return make_bad_frame_scenario(rng)
    return make_heartbeat_scenario(rng)


class WsLifecycleModelTest(unittest.TestCase):
    def setUp(self):
        self.modules, _, _ = _fake_modules()

    def run_scenario(self, scenario):
        return ModelRunner(scenario, self.modules).run()

    def test_seeded_state_machine_lifecycle(self):
        seeds = list(range(75))
        for seed in seeds:
            scenario, expect_expired, expected = make_seeded_scenario(seed)
            with self.subTest(seed=seed, category=seed % 5):
                runner = self.run_scenario(scenario)
                runner.check(self, expect_expired, expected)
        self.assertEqual(len(seeds), 75)

    def test_backoff_grows_caps_and_resets_after_steady_connection(self):
        attempts = [{"connect": "error", "connect_advance": 0} for _ in range(8)]
        attempts.append({"connect": "ok", "connect_advance": 61.0, "frames": [], "end_mode": "end",
                         "heartbeat": "hang"})
        attempts.append({"connect": "error", "connect_advance": 0})
        scenario = {"attempts": attempts, "max_reconnects": len(attempts)}
        runner = self.run_scenario(scenario)
        runner.check(self, False, [])
        self.assertEqual(runner.stop.slept, [1, 2, 4, 8, 16, 32, 60, 60, 1, 2])
        self.assertEqual(runner.states, ["up", "down"] * len(attempts))

    def test_stop_injection_at_every_stage_cleans_up(self):
        stages = ["before_start", "up", "connect", "frame", "ack", "pull", "deliver",
                  "heartbeat_hang", "heartbeat_return", "heartbeat_error", "down"]
        for stage in stages:
            with self.subTest(stage=stage):
                rng = random.Random(4242)
                scenario, expect_expired, expected = make_stop_scenario(rng, stage=stage)
                runner = self.run_scenario(scenario)
                runner.check(self, expect_expired, expected)
                self.assertTrue(runner.stop.is_set(), "stop must be set for stage %s" % stage)
                if stage != "before_start":
                    self.assertEqual(runner.states[-1], "down")
                    self.assertEqual(runner.states.count("up"), len(runner.stop.slept) + 1,
                                     "no reconnect may start after stop")
                else:
                    self.assertEqual(runner.states, [])
                    self.assertEqual(runner.stop.slept, [])

    def test_bad_frames_warn_per_stage_and_keep_delivering(self):
        rng = random.Random(777)
        scenario, _, expected = make_bad_frame_scenario(rng)
        runner = self.run_scenario(scenario)
        runner.check(self, False, expected)
        self.assertEqual(runner.delivered, BAD_FRAME_DELIVERED)
        self.assertEqual(set(runner.client.acks), BAD_FRAME_ACKS)
        self.assertNotIn("s_json_skip", runner.client.acks)
        self.assertNotIn("m_json_should_skip", runner.delivered)
        output = runner.stderr.getvalue()
        found = set()
        for line in output.splitlines():
            for part in line.split("stage=")[1:]:
                found.add(part.split(" ", 1)[0])
        self.assertEqual(found, BAD_FRAME_STAGES, output)
        self.assertEqual(runner.client.api_calls.count("improto.PullPacketsBySidsRequest"), 1)
        self.assertEqual(runner.client.api_calls.count("messages.PullMessagesByIdsRequest"), 1)
        self.assertEqual(runner.tracker.run_reports[0]["tasks"], 3)
        self.assertEqual(runner.client.heartbeat_stopped, 1)

    def test_heartbeat_auth_expired_terminates_without_reconnect(self):
        rng = random.Random(99)
        scenario, expect_expired, expected = make_auth_scenario(rng)
        runner = self.run_scenario(scenario)
        runner.check(self, expect_expired, expected)


if __name__ == "__main__":
    unittest.main()
