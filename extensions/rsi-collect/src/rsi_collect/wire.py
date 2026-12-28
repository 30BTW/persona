"""Extension protocol transport: one JSON message per line on stdin and stdout."""
from __future__ import annotations

import json
import queue
import threading

# Answered on the reader thread, so requests sent right behind the handshake never overtake it.
INLINE = frozenset(("manifest", "initialize", "ping"))
STOP = object()


class RpcError(Exception):
    """An error answer. The message is shown to people and must never carry a secret or message body."""

    def __init__(self, message, code=""):
        super().__init__(message)
        self.message = message
        self.code = code


class Peer:
    def __init__(self, reader, writer, handle, workers=4, grace=2.0):
        self._reader = reader
        self._writer = writer
        self._handle = handle
        self._lock = threading.Lock()
        self._queue = queue.Queue()
        self._condition = threading.Condition()
        self._pending = 0
        self._workers = []
        self._worker_limit = workers
        self._grace = grace

    def serve(self):
        """Answer requests until the hub closes the stream, then let running ones finish briefly."""
        try:
            for line in self._reader:
                try:
                    msg = json.loads(line)
                except (ValueError, RecursionError):
                    continue
                if not isinstance(msg, dict) or not isinstance(msg.get("method"), str):
                    continue
                if msg["method"] in INLINE:
                    self._answer(msg)
                else:
                    self._submit(msg)
        finally:
            self._drain()

    def _submit(self, msg):
        with self._condition:
            self._pending += 1
            if len(self._workers) < self._worker_limit:
                worker = threading.Thread(target=self._work, daemon=True)
                self._workers.append(worker)
                worker.start()
        self._queue.put(msg)

    def _work(self):
        while True:
            msg = self._queue.get()
            if msg is STOP:
                return
            try:
                self._answer(msg)
            finally:
                with self._condition:
                    self._pending -= 1
                    if self._pending == 0:
                        self._condition.notify_all()

    def _drain(self):
        with self._condition:
            if self._pending:
                self._condition.wait_for(lambda: self._pending == 0, timeout=self._grace)
            workers = list(self._workers)
        for _ in workers:
            self._queue.put(STOP)

    def _answer(self, msg):
        out = {"id": msg.get("id")}
        params = msg.get("params")
        try:
            out["result"] = self._handle(msg["method"], params if isinstance(params, dict) else {})
        except RpcError as exc:
            out["error"] = {"message": exc.message}
            if exc.code:
                out["error"]["code"] = exc.code
        except Exception as exc:  # the hub must always get an answer; the type alone reveals nothing private
            out["error"] = {"message": f"Internal error ({type(exc).__name__})", "code": "internal"}
        if out["id"] is None:
            return
        line = json.dumps(out, ensure_ascii=False, separators=(",", ":")) + "\n"
        with self._lock:
            try:
                self._writer.write(line)
                self._writer.flush()
            except (OSError, ValueError):
                pass  # the hub closed its stream; serve ends on its own
