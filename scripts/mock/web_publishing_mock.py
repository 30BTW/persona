"""Published pages with page storage and owner sign-in (#26565, #26631), a domain of scripts/mock/mock_domains.py.

MOCK_WEB_PUBLISHING=1 makes the mock hub a hub with web publishing whose publishing origin is
`http://localhost:<the mock's port>` (the app pairs with 127.0.0.1, so the two are separate origins), and serves:
  - the owner API: GET /api/v1/artifacts/config, GET /api/v1/artifacts (with state_bytes, state_key_count and
    owner_state_locked), GET /api/v1/artifacts/{id}, GET …/{id}/link, …/{id}/versions, POST …/{id}/preview-token,
    PATCH /api/v1/artifacts/{id} (owner_state_locked with expected_revision), POST …/{id}/permanent-delete,
    GET /api/v1/artifact-drafts (none);
  - page sign-in: POST /api/v1/artifacts/owner-session ({"artifact_id"} or {"return_to"}: public_url, claim_url with a
    60-second one-time code), POST /api/v1/artifacts/owner-sessions/revoke-all;
  - page data: GET /api/v1/artifacts/{id}/state (scope, prefix, limit, cursor), GET|DELETE …/state/item (scope, key,
    If-Match), DELETE …/state (scope=all|mine|public-read), GET …/state/export;
  - the publishing origin: /s/<token>/ (a page that asks __state/_session and shows whether it sees the owner, with a
    "Sign in with Persona" link for visitors), /s/<token>/__persona/claim?c= (sets `persona_owner_dev` only on a
    top-level navigation, `Sec-Fetch-Dest: document`, then 303 to the page), /s/<token>/__persona/login?return_to=
    (302 to the app origin's /artifacts/sign-in), /s/<token>/__state/_session and …/__state/<scope>/item?key=, and a
    preview page at /p/<token>/.
Three made-up pages: Trip checklist (online, with data in both scopes), Reading tracker (online, no data) and Old
launch notes (taken down, with data). GET /mock/web_publishing answers the sessions, the claim requests' headers and
the API calls; ?reset=1 puts the fixtures back, ?refuse_claims=<n> makes the next n claim links sign nobody in (so a
page shows what its stored sign-in gives) and ?auto_sign_in=on makes a visitor page follow its own sign-in link at once
(for the apps' handling of it; off again with off). scripts/mock/test_web_publishing_mock.py drives it.
"""
import copy
import json
import os
import secrets
import threading
import time
from datetime import datetime, timedelta, timezone
from urllib.parse import quote, urlencode

MODE = os.environ.get("MOCK_WEB_PUBLISHING", "")

HELP = ("MOCK_WEB_PUBLISHING=1  web publishing with page storage and owner sign-in (#26565, #26631): publishing origin "
        "http://localhost:<port>, three made-up pages (one with data in both scopes, one taken down with data), the owner "
        "API (owner-session, revoke-all, state list/item/clear/export, the read-only lock) and the pages themselves "
        "with __persona/claim, __persona/login and __state/_session; GET /mock/web_publishing shows sessions and claims, "
        "?reset=1 starts over")

COOKIE = "persona_owner_dev"


def _ts(days=0, hours=0):
    return (datetime.now(timezone.utc) - timedelta(days=days, hours=hours)).strftime("%Y-%m-%dT%H:%M:%SZ")


def _item(value, by, hours, rev=1):
    return {"value": value, "rev": rev, "by": by, "at": _ts(hours=hours)}


PAGES = [
    {"artifact_id": "art_trip", "token": "trip_token", "title": "Trip checklist", "summary": "Packing and day plans",
     "status": "active", "revision": 4, "locked": False, "views": 23,
     "state": {
         "mine": {
             "todos": _item([{"text": "Book the ferry", "done": True}, {"text": "Pack rain jackets", "done": False},
                             {"text": "Print the museum tickets", "done": False}], "owner_page", 2, rev=7),
             "settings/theme": _item({"theme": "sunrise", "compact": False}, "owner_page", 30, rev=2),
             "progress:day-1": _item({"walked_km": 8.4, "photos": 37, "note": "Harbour at dawn"}, "assistant", 5, rev=3),
             "progress:day-2": _item({"walked_km": 5.1, "photos": 12}, "owner_app", 1),
         },
         "public-read": {
             "schedule": _item({"day": 1, "stops": ["Old town", "Harbour", "Night market"]}, "owner_page", 26, rev=4),
             "announcement": _item("Meeting point moved to the north gate.", "assistant", 3),
         },
     }},
    {"artifact_id": "art_reading", "token": "reading_token", "title": "Reading tracker", "summary": "Books this winter",
     "status": "active", "revision": 2, "locked": False, "views": 5, "state": {"mine": {}, "public-read": {}}},
    {"artifact_id": "art_old", "token": "old_token", "title": "Old launch notes", "summary": "Retired page",
     "status": "revoked", "revision": 6, "locked": True, "views": 41,
     "state": {"mine": {"draft": _item({"lines": 12}, "owner_page", 200),
                        "votes": _item({"yes": 4, "no": 1}, "owner_page", 190)},
               "public-read": {"banner": _item("We launched!", "owner_app", 180)}}},
]


def _size(value):
    return len(json.dumps(value, ensure_ascii=False, separators=(",", ":")).encode())


class WebPublishing:
    def __init__(self):
        self.lock = threading.Lock()
        self.reset()

    def reset(self):
        with self.lock:
            self.pages = copy.deepcopy(PAGES)
            self.claims = {}  # code -> {artifact_id, return_to, expires}
            self.sessions = {}  # sid -> {"revoked": bool}
            self.claim_requests = []  # what each claim request carried
            self.calls = []
            self.refuse_claims = 0  # ?refuse_claims=<n>: the next n claim links sign nobody in
            self.auto_sign_in = False  # ?auto_sign_in=on: a visitor page follows its own sign-in link at once

    # ---- helpers ----

    def page(self, artifact_id):
        return next((p for p in self.pages if p["artifact_id"] == artifact_id), None)

    def page_by_token(self, token):
        return next((p for p in self.pages if p["token"] == token), None)

    @staticmethod
    def port(h):
        return h.server.server_address[1]

    def origin(self, h):
        return "http://localhost:%d" % self.port(h)

    def app_origin(self, h):
        return "http://127.0.0.1:%d" % self.port(h)

    def usage(self, p):
        mine, public = p["state"]["mine"], p["state"]["public-read"]
        return {"mine_bytes": sum(_size(i["value"]) for i in mine.values()), "mine_keys": len(mine),
                "public_read_bytes": sum(_size(i["value"]) for i in public.values()), "public_read_keys": len(public)}

    def dto(self, h, p):
        u = self.usage(p)
        active = p["status"] == "active"
        return {
            "artifact_id": p["artifact_id"], "title": p["title"], "summary": p["summary"], "status": p["status"],
            "expired": False, "current_version": 3, "revision": p["revision"], "network_level": "standard",
            "allow_downloads": False, "entry_path": "index.html", "content_sha256": "sha-" + p["artifact_id"],
            "total_bytes": 18432, "file_count": 3, "auto_update_enabled": False, "can_toggle_auto_update": True,
            "view_count": p["views"], "url": (self.origin(h) + "/s/" + p["token"] + "/") if active else None,
            "expires_at": _ts(days=-30), "revoked_at": None if active else _ts(days=6),
            "revoked_by_kind": None if active else "owner", "created_at": _ts(days=12), "updated_at": _ts(days=1),
            "state_bytes": u["mine_bytes"] + u["public_read_bytes"], "state_key_count": u["mine_keys"] + u["public_read_keys"],
            "owner_state_locked": p["locked"],
        }

    def item_dto(self, key, scope, it, values):
        out = {"key": key, "scope": scope, "rev": it["rev"], "bytes": _size(it["value"]), "updated_at": it["at"],
               "updated_by": it["by"]}
        if values:
            out["value"] = it["value"]
        return out

    def owner_bytes(self):
        return sum(self.usage(p)["mine_bytes"] + self.usage(p)["public_read_bytes"] for p in self.pages)

    def note(self, method, path):
        self.calls.append(method + " " + path)

    # ---- owner API ----

    def config(self, h, req):
        return h.send_json({"enabled": True, "public_origin": self.origin(h), "mode": "path", "default_network": "standard",
                            "default_allow_downloads": False, "default_expiry_days": 30, "globally_paused": False,
                            "limits": {"max_site_bytes": 52428800, "max_file_bytes": 10485760, "max_files_per_site": 1000}})

    def list(self, h, req):
        with self.lock:
            return h.send_json({"artifacts": [self.dto(h, p) for p in self.pages], "globally_paused": False})

    def drafts(self, h, req):
        return h.send_json({"drafts": []})

    def one(self, h, req):
        with self.lock:
            p = self.page(req.match["id"])
            if p is None:
                return h.send_json({"error": "Not found", "code": "not_found"}, 404)
            if req.method == "PATCH":
                body = req.json()
                self.note("PATCH", req.path)
                if body.get("expected_revision") != p["revision"]:
                    return h.send_json({"error": "This page changed.", "code": "revision_conflict"}, 409)
                if "owner_state_locked" in body:
                    p["locked"] = bool(body["owner_state_locked"])
                p["revision"] += 1
            return h.send_json({"artifact": self.dto(h, p)})

    def link(self, h, req):
        p = self.page(req.match["id"])
        if p is None:
            return h.send_json({"error": "Not found", "code": "not_found"}, 404)
        return h.send_json({"url": self.origin(h) + "/s/" + p["token"] + "/"})

    def versions(self, h, req):
        return h.send_json({"versions": [
            {"version": 3, "title": "Trip checklist", "network_level": "standard", "allow_downloads": False,
             "content_sha256": "sha-3", "total_bytes": 18432, "file_count": 3, "by_kind": "assistant_confirmed",
             "created_at": _ts(days=1)},
            {"version": 1, "title": "Trip checklist", "network_level": "standard", "allow_downloads": False,
             "content_sha256": "sha-1", "total_bytes": 9216, "file_count": 2, "by_kind": "owner", "created_at": _ts(days=12)}]})

    def preview_token(self, h, req):
        return h.send_json({"preview_url": self.origin(h) + "/p/preview_" + req.match["id"] + "/",
                            "expires_at": _ts(hours=-1)})

    def permanent_delete(self, h, req):
        with self.lock:
            p = self.page(req.match["id"])
            if p is None:
                return h.send_json({"error": "Not found", "code": "not_found"}, 404)
            if p["status"] != "revoked":
                return h.send_json({"error": "Take the page down first.", "code": "not_revoked"}, 409)
            self.pages.remove(p)
            self.note("POST", req.path)
            return h.send_json({"artifact_id": p["artifact_id"], "deleted": True, "audit_id": "1"})

    def owner_session(self, h, req):
        body = req.json()
        with self.lock:
            artifact_id, return_to = body.get("artifact_id") or "", body.get("return_to") or ""
            if bool(artifact_id) == bool(return_to):
                return h.send_json({"error": "Invalid request", "code": "invalid_request"}, 400)
            if artifact_id:
                p = self.page(artifact_id)
                if p is None:
                    return h.send_json({"error": "Not found", "code": "not_found"}, 404)
                return_to = "/s/" + p["token"] + "/"
            else:
                token = return_to[3:].split("/", 1)[0] if return_to.startswith("/s/") else ""
                p = self.page_by_token(token)
                if p is None:
                    return h.send_json({"error": "Not found", "code": "not_found"}, 404)
            if p["status"] != "active":
                return h.send_json({"error": "The page is not online.", "code": "not_active"}, 409)
            code = secrets.token_urlsafe(24)
            self.claims[code] = {"artifact_id": p["artifact_id"], "return_to": return_to, "expires": time.time() + 60}
            self.note("POST", "/api/v1/artifacts/owner-session " + ("artifact_id" if artifact_id else "return_to"))
            return h.send_json({"public_url": self.origin(h) + "/s/" + p["token"] + "/",
                                "claim_url": self.origin(h) + "/s/" + p["token"] + "/__persona/claim?" + urlencode({"c": code}),
                                "claim_expires_at": datetime.fromtimestamp(time.time() + 60, timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")})

    def revoke_all(self, h, req):
        with self.lock:
            n = sum(1 for s in self.sessions.values() if not s["revoked"])
            for s in self.sessions.values():
                s["revoked"] = True
            self.note("POST", req.path)
            return h.send_json({"revoked": n})

    def state_list(self, h, req):
        q = req.query
        scope = (q.get("scope") or ["mine"])[0]
        prefix = (q.get("prefix") or [""])[0]
        limit = min(int((q.get("limit") or ["100"])[0]), 200)
        cursor = (q.get("cursor") or [""])[0]
        with self.lock:
            p = self.page(req.match["id"])
            if p is None:
                return h.send_json({"error": "Not found", "code": "not_found"}, 404)
            if scope not in ("mine", "public-read"):
                return h.send_json({"error": "Invalid request", "code": "invalid_request"}, 400)
            keys = sorted(k for k in p["state"][scope] if k.startswith(prefix) and (not cursor or k > cursor))
            page, rest = keys[:limit], keys[limit:]
            return h.send_json({
                "items": [self.item_dto(k, scope, p["state"][scope][k], False) for k in page],
                "next_cursor": page[-1] if rest else None,
                "usage": self.usage(p), "owner_bytes": self.owner_bytes(),
                "limits": {"max_value_bytes": 262144, "max_page_bytes": 10485760, "max_page_keys": 5000,
                           "max_owner_bytes": 104857600},
                "locked": p["locked"]})

    def state_item(self, h, req):
        scope = (req.query.get("scope") or [""])[0]
        key = (req.query.get("key") or [""])[0]
        with self.lock:
            p = self.page(req.match["id"])
            if p is None or scope not in ("mine", "public-read"):
                return h.send_json({"error": "Not found", "code": "not_found"}, 404)
            it = p["state"][scope].get(key)
            if req.method == "GET":
                if it is None:
                    return h.send_json({"error": "Not found", "code": "not_found"}, 404)
                return h.send_json({"item": self.item_dto(key, scope, it, True)})
            want = h.headers.get("If-Match", "").strip().strip('"')
            if want and (it is None or str(it["rev"]) != want):
                return h.send_json({"error": "This value changed.", "code": "revision_conflict"}, 409)
            self.note("DELETE", req.path + " " + scope + " " + key)
            return h.send_json({"deleted": p["state"][scope].pop(key, None) is not None})

    def state_clear(self, h, req):
        scope = (req.query.get("scope") or ["all"])[0]
        with self.lock:
            p = self.page(req.match["id"])
            if p is None:
                return h.send_json({"error": "Not found", "code": "not_found"}, 404)
            scopes = ["mine", "public-read"] if scope == "all" else [scope]
            n = 0
            for sc in scopes:
                n += len(p["state"][sc])
                p["state"][sc] = {}
            self.note("DELETE", req.path + " " + scope)
            return h.send_json({"deleted": n})

    def state_export(self, h, req):
        with self.lock:
            p = self.page(req.match["id"])
            if p is None:
                return h.send_json({"error": "Not found", "code": "not_found"}, 404)
            self.note("GET", req.path)
            out = {"format": "persona.artifact.state.v1", "artifact_id": p["artifact_id"], "title": p["title"],
                   "version": 3, "exported_at": _ts(),
                   "scopes": {sc: {k: {"value": it["value"], "rev": it["rev"], "updated_at": it["at"], "updated_by": it["by"]}
                                   for k, it in p["state"][sc].items()} for sc in ("mine", "public-read")}}
            return h.send_json(out, headers={"Content-Disposition": 'attachment; filename="page-data-%s.json"' % p["artifact_id"]})

    # ---- the publishing origin ----

    def owner_of(self, h):
        for part in h.headers.get("Cookie", "").split(";"):
            name, _, value = part.strip().partition("=")
            if name == COOKIE and value in self.sessions and not self.sessions[value]["revoked"]:
                return True
        return False

    def send_page(self, h, status, html, headers=()):
        data = html.encode()
        h.send_response(status)
        h.send_header("Content-Type", "text/html; charset=utf-8")
        h.send_header("Content-Length", str(len(data)))
        h.send_header("Cache-Control", "no-store")
        for k, v in headers:
            h.send_header(k, v)
        h.end_headers()
        h.wfile.write(data)

    def redirect(self, h, status, location, headers=()):
        h.send_response(status)
        h.send_header("Location", location)
        h.send_header("Content-Length", "0")
        h.send_header("Cache-Control", "no-store")
        for k, v in headers:
            h.send_header(k, v)
        h.end_headers()

    def site(self, h, req):
        token, rest = req.match["token"], req.match["rest"]
        with self.lock:
            p = self.page_by_token(token)
            if p is None or p["status"] != "active":
                return self.send_page(h, 404, "<h1>404</h1>")
            if rest == "__persona/claim":
                code = (req.query.get("c") or [""])[0]
                dest = h.headers.get("Sec-Fetch-Dest", "")
                self.claim_requests.append({"sec_fetch_dest": dest, "sec_fetch_site": h.headers.get("Sec-Fetch-Site", ""),
                                            "known_code": code in self.claims})
                claim = self.claims.get(code) if dest == "document" else None
                if claim is not None and self.refuse_claims > 0:
                    self.refuse_claims -= 1
                    claim = None
                if claim is None or claim["expires"] < time.time():
                    return self.redirect(h, 303, "/s/" + token + "/")
                del self.claims[code]
                sid = secrets.token_urlsafe(32)
                self.sessions[sid] = {"revoked": False}
                return self.redirect(h, 303, claim["return_to"], [
                    ("Set-Cookie", "%s=%s; HttpOnly; SameSite=Lax; Path=/; Max-Age=2592000" % (COOKIE, sid)),
                    ("Referrer-Policy", "no-referrer")])
            if rest == "__persona/login":
                back = (req.query.get("return_to") or ["/s/" + token + "/"])[0]
                return self.redirect(h, 302, self.app_origin(h) + "/artifacts/sign-in?" + urlencode({"return_to": back}))
            if rest == "__state/_session":
                owner = self.owner_of(h)
                return h.send_json({"mode": "owner" if owner else "visitor", "canWriteMine": owner and not p["locked"],
                                    "canWritePublic": owner and not p["locked"]})
            if rest.startswith("__state/") and rest.endswith("/item"):
                scope = rest.split("/")[1]
                key = (req.query.get("key") or [""])[0]
                if scope == "mine" and not self.owner_of(h):
                    return h.send_json({"code": "OWNER_REQUIRED", "error": "Sign in as the owner."}, 401)
                it = p["state"].get(scope, {}).get(key)
                return h.send_json(None if it is None else {"key": key, "scope": scope, "value": it["value"], "rev": it["rev"]})
            if rest == "":
                html = PAGE_HTML.replace("{{title}}", p["title"]).replace("{{auto}}", "true" if self.auto_sign_in else "false")
                return self.send_page(h, 200, html.replace("{{login}}", "/s/%s/__persona/login?return_to=%s" % (token, quote("/s/%s/" % token, safe=""))))
            return self.send_page(h, 404, "<h1>404</h1>")

    def preview(self, h, req):
        return self.send_page(h, 200, PREVIEW_HTML)

    def state(self, h, req):
        if "reset" in req.query:
            self.reset()
        with self.lock:
            if "refuse_claims" in req.query:
                self.refuse_claims = int(req.query["refuse_claims"][0])
            if "auto_sign_in" in req.query:
                self.auto_sign_in = req.query["auto_sign_in"][0] == "on"
            return h.send_json({"sessions": [{"revoked": s["revoked"]} for s in self.sessions.values()],
                                "claim_requests": list(self.claim_requests), "calls": list(self.calls)})


PAGE_HTML = """<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{title}}</title><style>
:root{color-scheme:light dark;font-family:-apple-system,system-ui,sans-serif}
body{margin:0;padding:24px;background:Canvas;color:CanvasText}
h1{font-size:26px;margin:0 0 4px}.who{display:inline-block;margin:8px 0 20px;padding:4px 10px;border-radius:999px;
background:rgba(52,199,89,.18);font-size:14px}.who.visitor{background:rgba(142,142,147,.2)}
li{margin:10px 0;font-size:17px}.done{text-decoration:line-through;opacity:.6}a{color:#0a84ff}
</style></head><body><h1>{{title}}</h1><div id="who" class="who visitor">Checking…</div>
<ul id="list"></ul><p id="signin" hidden><a href="{{login}}">Sign in with Persona</a></p>
<script>
const h={"X-Persona-State":"1"};
fetch("__state/_session",{headers:h}).then(r=>r.json()).then(s=>{
  const who=document.getElementById("who");
  if(s.mode==="owner"){who.textContent="Signed in as the owner";who.className="who";
    fetch("__state/mine/item?key=todos",{headers:h}).then(r=>r.json()).then(it=>{
      for(const t of (it&&it.value)||[]){const li=document.createElement("li");li.textContent=(t.done?"\\u2713 ":"\\u25CB ")+t.text;
        if(t.done)li.className="done";document.getElementById("list").appendChild(li);}});
  }else{who.textContent="Visitor: read-only";const a=document.querySelector("#signin a");document.getElementById("signin").hidden=false;
    if({{auto}})location.href=a.getAttribute("href");}
});
</script></body></html>"""

PREVIEW_HTML = """<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Preview</title></head><body style="font-family:-apple-system;padding:24px"><h1>Preview</h1></body></html>"""


def register(d):
    d.help(HELP)
    if MODE != "1":
        return
    wp = WebPublishing()
    d.route("GET", "/api/v1/artifacts/config", wp.config)
    d.route("GET", "/api/v1/artifacts", wp.list)
    d.route("GET", "/api/v1/artifact-drafts", wp.drafts)
    d.route("POST", "/api/v1/artifacts/owner-session", wp.owner_session)
    d.route("POST", "/api/v1/artifacts/owner-sessions/revoke-all", wp.revoke_all)
    d.route("GET", r"/api/v1/artifacts/(?P<id>[A-Za-z0-9_-]+)/state", wp.state_list)
    d.route("DELETE", r"/api/v1/artifacts/(?P<id>[A-Za-z0-9_-]+)/state", wp.state_clear)
    d.route(("GET", "DELETE"), r"/api/v1/artifacts/(?P<id>[A-Za-z0-9_-]+)/state/item", wp.state_item)
    d.route("GET", r"/api/v1/artifacts/(?P<id>[A-Za-z0-9_-]+)/state/export", wp.state_export)
    d.route("GET", r"/api/v1/artifacts/(?P<id>[A-Za-z0-9_-]+)/link", wp.link)
    d.route("GET", r"/api/v1/artifacts/(?P<id>[A-Za-z0-9_-]+)/versions", wp.versions)
    d.route("POST", r"/api/v1/artifacts/(?P<id>[A-Za-z0-9_-]+)/preview-token", wp.preview_token)
    d.route("POST", r"/api/v1/artifacts/(?P<id>[A-Za-z0-9_-]+)/permanent-delete", wp.permanent_delete)
    d.route(("GET", "PATCH"), r"/api/v1/artifacts/(?P<id>[A-Za-z0-9_-]+)", wp.one)
    d.route("GET", r"/s/(?P<token>[A-Za-z0-9_-]+)/(?P<rest>.*)", wp.site)
    d.route("GET", r"/p/(?P<token>[A-Za-z0-9_-]+)/", wp.preview)
    d.route("GET", "/mock/web_publishing", wp.state)
    d.on_reset(wp.reset)
