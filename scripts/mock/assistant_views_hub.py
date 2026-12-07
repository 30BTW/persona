#!/usr/bin/env python3
"""Loopback-only rich-view fixture using the shared assistant examples.

python3 scripts/mock/assistant_views_hub.py --port 0 --port-file /tmp/view-hub.port
The mock has no real accounts, outbound actions or production conversations.
"""
import argparse
import copy
import importlib.util
import json
import os
from pathlib import Path
import signal
import sys
from http.server import ThreadingHTTPServer
from urllib.parse import urlparse


def long_view(view):
    """The sample with its steps listed four more times over: taller than a pinned card's share of an iPhone's page."""
    long = copy.deepcopy(view)
    items = long["sections"][0]["items"]
    steps = [item for item in items if item["type"] == "row"]
    for n in range(2, 6):
        items += [dict(step, key=f"{step['key']}_{n}", title=f"{step['title']} {n}") for step in steps]
    return long


def pinned_view(view, entry_count=3, needs_look=None):
    """The sample as the hub pins a progress summary (#23000, #25535): a leading status line (the Summary tray says it
    over the card), the counts its transcript line shows, and the hub's own entry number for the Summary entry
    (entry_count, #25549) and its New (needs_look, #24076). entry_count None: a hub from before them."""
    pinned = copy.deepcopy(view)
    pinned["sections"].insert(0, {"key": "status", "items": [{"type": "text", "text": "18:38 更新", "style": "caption"}]})
    pinned["counts"] = [{"label": "已完成", "count": 1, "color": "green"}, {"label": "剩余", "count": 2, "color": "blue"}]
    if entry_count is not None:
        pinned["entry_count"] = entry_count
    if needs_look is not None:
        pinned["needs_look"] = needs_look
    return pinned


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--port", type=int, default=0)
    parser.add_argument("--port-file", type=Path)
    parser.add_argument("--timeout", type=int, default=1800)
    args = parser.parse_args()
    if not 0 <= args.port <= 65535 or args.timeout <= 0:
        parser.error("port must be 0–65535 and timeout must be positive")

    os.environ["MOCK_TASKS"] = "1"
    path = Path(__file__).with_name("mock_hub.py")
    spec = importlib.util.spec_from_file_location("assistant_view_mock_base", path)
    base = importlib.util.module_from_spec(spec)
    sys.modules[spec.name] = base
    spec.loader.exec_module(base)
    samples = Path(__file__).resolve().parents[2] / "schema/extension/examples/assistant"
    initial = json.loads((samples / "progress.json").read_text())
    updated = json.loads((samples / "progress-updated.json").read_text())
    conversation = base.ASK1
    now = base.ago()
    original = {"id": "view_progress", "conversation": conversation, "version": 1, "view": initial,
                "created_at": now, "updated_at": now}
    latest = copy.deepcopy(original)
    feed = {"id": "feed_view_progress", "conversation": conversation, "at": now,
            "kind": "view", "ref": original["id"], "body": {"view": original}}
    base.TODOS = []
    base.TASK_FEED[conversation] = [feed]
    features = base.features
    base.features = lambda: features() + ["assistant_views"]

    def publish(view):
        event = {"type": "assistant_view", "conversation": conversation, "view": view}
        with base.FAULT_LOCK:
            targets = [client["send"] for client in base.CLIENTS.values()]
        for send in targets:
            try:
                send(event)
            except OSError:
                pass

    opened = {"n": 0}

    class Handler(base.H):
        def do_GET(self):
            route = urlparse(self.path).path
            if route == "/mock/views/status":
                with base.FAULT_LOCK:
                    connected = len(base.CLIENTS)
                return self.send_json({"connected": connected})
            if route == "/mock/views/opened":
                # how many `opened` actions the app sent (#24076)
                return self.send_json({"opened": opened["n"]})
            if route == f"/api/v1/assistant/conversations/{conversation}/feed":
                return self.send_json({"items": [feed], "plans": {}, "views": {latest["id"]: latest}})
            return super().do_GET()

        def do_POST(self):
            nonlocal latest
            route = urlparse(self.path).path
            if route == "/mock/views/update":
                latest = dict(original, version=2, view=updated, updated_at=base.ago())
                publish(latest)
                return self.send_json({"ok": True, "version": 2})
            if route == "/mock/views/pin":
                # the card pinned to the top of the conversation (#23000), as the progress summary is
                latest = dict(original, version=2, pin="top", view=pinned_view(initial), updated_at=base.ago())
                publish(latest)
                return self.send_json({"ok": True, "version": 2})
            if route == "/mock/views/pin-look":
                # the summary with something the owner has not looked at yet (needs_look, #24076)
                latest = dict(original, version=2, pin="top", view=pinned_view(initial, needs_look=True), updated_at=base.ago())
                publish(latest)
                return self.send_json({"ok": True, "version": 2})
            if route == "/mock/views/pin-old":
                # the summary from a hub before entry_count and needs_look (#25549): the entry shows no number
                latest = dict(original, version=2, pin="top", view=pinned_view(initial, entry_count=None), updated_at=base.ago())
                publish(latest)
                return self.send_json({"ok": True, "version": 2})
            if route == f"/api/v1/assistant/conversations/{conversation}/views/{latest['id']}/actions":
                body = json.loads(self.rfile.read(int(self.headers.get("Content-Length") or 0)) or b"{}")
                if body.get("action") != "opened":
                    return self.send_json({"error": "this fixture answers only opened", "code": "unknown_action"}, 400)
                opened["n"] += 1
                # the hub draws the card again without needs_look: what it showed no longer needs the owner's look
                view = dict(latest["view"])
                view.pop("needs_look", None)
                latest = dict(latest, version=latest["version"] + 1, view=view, updated_at=base.ago())
                publish(latest)
                return self.send_json({"action": {"id": body.get("client_msg_id", ""), "action": "opened", "state": "done"}})
            if route == "/mock/views/pin-long":
                # a pinned card longer than its share of the page: the open card scrolls inside (#23000)
                latest = dict(original, version=2, pin="top", view=pinned_view(long_view(initial)), updated_at=base.ago())
                publish(latest)
                return self.send_json({"ok": True, "version": 2})
            if route == "/mock/views/pin-new":
                # a newer run's card takes the pin (#23000): it arrives folded; the old card's next version has no pin
                at = base.ago()
                newer = dict(original, id="view_progress_next", version=1, pin="top", view=pinned_view(updated),
                             created_at=at, updated_at=at)
                publish(newer)
                latest = dict(latest, version=latest["version"] + 1, updated_at=at)
                latest.pop("pin", None)
                publish(latest)
                return self.send_json({"ok": True, "version": 1})
            if route == "/mock/views/stale":
                publish(original)
                return self.send_json({"ok": True, "version": 1})
            if route == "/mock/views/reset":
                latest = copy.deepcopy(original)
                opened["n"] = 0
                return self.send_json({"ok": True})
            return super().do_POST()

    server = ThreadingHTTPServer(("127.0.0.1", args.port), Handler)
    server.daemon_threads = True
    base.PORT = server.server_port
    base.ENDPOINTS.append(base.endpoint("127.0.0.1", server.server_port, "http", "lan"))
    if args.port_file:
        args.port_file.write_text(str(server.server_port))

    def stop(*_):
        raise KeyboardInterrupt

    signal.signal(signal.SIGTERM, stop)
    signal.signal(signal.SIGALRM, stop)
    signal.alarm(args.timeout)
    print(f"READY: assistant view mock at 127.0.0.1:{server.server_port}", flush=True)
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        print("STOPPED: assistant view mock", flush=True)
    finally:
        server.server_close()


if __name__ == "__main__":
    main()
