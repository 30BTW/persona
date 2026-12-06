"""Core Tasks for the clients' Tasks pages (#24266), MOCK_CORE_TASKS=1: the Core Task read routes (GET /api/v1/tasks,
/tasks/revision, /tasks/{id}, /tasks/{id}/timeline) over a few made-up tasks, idle ones saying why they are idle
(`idle`, schema/wire/task-core.schema.json), with the hello's tasks_contracts_v1 / tasks_write_routes_v1 and the
roster's per-manager flags. MOCK_CORE_TASKS=old sends the same tasks without `idle`, as a hub from before #24266.
Read-only: the write routes are not served."""
import os
from datetime import datetime, timedelta, timezone

MODE = os.environ.get("MOCK_CORE_TASKS", "")


def _at(hours):
    return (datetime.now(timezone.utc) - timedelta(hours=hours)).strftime("%Y-%m-%dT%H:%M:%SZ")


def _tasks():
    rows = [
        ("todo_demo_stopped", "Fix the login button layout", "idle", 26 * 24, {"reason": "stopped", "since": _at(26 * 24)}),
        ("todo_demo_failed", "Deploy the team dashboard", "idle", 27 * 24, {"reason": "start_failed", "since": _at(27 * 24)}),
        ("todo_demo_offline", "Sync the calendar to the phone", "idle", 5, {"reason": "computer_offline"}),
        ("todo_demo_queued", "Run the performance benchmark", "idle", 1, {"reason": "queued", "since": _at(1)}),
        ("todo_demo_finished", "Export the invoice data", "idle", 3, {"reason": "finished", "since": _at(3)}),
        ("todo_demo_new", "Tidy the weekly report template", "idle", 30, {"reason": "not_started"}),
        ("todo_demo_working", "Improve search ranking", "working", 0.2, None),
        ("todo_demo_ask", "Confirm the release date", "needs_you", 0.5, None),
    ]
    out = []
    for tid, title, phase, hours, idle in rows:
        t = {"id": tid, "manager": "assistant", "title": title, "phase": phase, "updated_at": _at(hours)}
        if idle and MODE != "old":
            t["idle"] = idle
        out.append(t)
    return out


def register(d):
    d.help("MOCK_CORE_TASKS=1  Core Task reads with idle tasks that say why (#24266); =old: the same tasks, no idle")
    if not MODE:
        return

    d.feature("tasks_contracts_v1", "tasks_write_routes_v1")

    def flag_managers():
        for m in d.hub.MANAGERS["list"]:
            m["tasks_contracts_v1"] = True
            m["tasks_write_routes_v1"] = True

    flag_managers()
    d.on_reset(flag_managers)

    def counts(rows):
        closed = sum(1 for t in rows if t["phase"] in ("done", "cancelled"))
        return {"open": len(rows) - closed, "closed": closed, "needs_you": sum(1 for t in rows if t["phase"] == "needs_you")}

    def task_list(h, req):
        rows = _tasks()
        f = (req.query.get("filter") or [""])[0]
        shown = [t for t in rows if f in ("", "active") and t["phase"] not in ("done", "cancelled")
                 or f == "needs_you" and t["phase"] == "needs_you"
                 or f == "closed" and t["phase"] in ("done", "cancelled")]
        h.send_json({"tasks": shown, "counts": counts(rows)})

    def detail(h, req):
        t = next((x for x in _tasks() if x["id"] == req.match["id"]), None)
        if t is None:
            return h.send_json({"error": "task not found", "code": "task_not_found"}, 404)
        task = dict(t, notes="A made-up task for screenshots.", created_at=_at(28 * 24), done_at=None, quiet=False, agents=[])
        h.send_json({"task": task, "criteria": [], "rounds": [], "decisions": []})

    d.route("GET", r"/api/v1/tasks/revision", lambda h, req: h.send_json({"revision": "mock-" + (MODE or "on")}))
    d.route("GET", r"/api/v1/tasks/(?P<id>[^/]+)/timeline",
            lambda h, req: h.send_json({"id": req.match["id"], "manager": "assistant", "events": []}))
    d.route("GET", r"/api/v1/tasks/(?P<id>[^/?]+)", detail)
    d.route("GET", r"/api/v1/tasks", task_list)
