"""Persona Messages for LarkAgentX. Only the host-provided Unix socket serves this API."""
import hashlib
import json
import mimetypes
import os
import re
import socketserver
import threading
import uuid
from http.server import BaseHTTPRequestHandler
from urllib.parse import parse_qs, quote, unquote, urlsplit

from . import docs, outbound
from .connector import ARCHIVE_MEDIA_MOST, _title, media_mime, rfc3339
from .emoji import EMOJI
from .real import _safe_http_url
from .wire import RpcError

PREFIX = "/api/v1/messaging/larkx/"
LARK_PREFIX = "/api/v1/lark/"
# Extension-to-extension calls arrive with the /api/v1/extensions/larkx prefix already stripped, so their paths
# start here. The hub's messaging write gate does not cover this prefix; the extension role is checked per call.
SENDER_PREFIX = "/outbound-sender/v1/"
MARKER = re.compile(r"\[表情:([a-zA-Z0-9_+-]{1,64})\]")
EMOJI_KEY = re.compile(r"[a-zA-Z0-9_+-]{1,64}")
# Human-facing recalled notice in the hub language (hub.locale at startup), shown when retained text is hidden.
RECALLED_NOTICES = {
    "zh-Hans": "消息已撤回",
    "en": "Message recalled",
    "ja": "メッセージは取り消されました",
}


class Problem(Exception):
    def __init__(self, status=400, code="invalid_params"):
        self.status, self.code = status, code


def number(value):
    if not re.fullmatch(r"[0-9]{1,16}", value):
        raise Problem()
    return int(value)


def _positive_int(value):
    return value if isinstance(value, int) and not isinstance(value, bool) and value > 0 else 0


def _media_part(row, index, media):
    """One protocol Part for an inbound media entry, or None for a kind this protocol does not draw."""
    path = "messages/%s/media/%d" % (quote(row["id"], safe=""), index)
    kind = media.get("kind")
    if kind in ("image", "sticker"):
        return {"kind": kind, "media": path}
    if kind == "file":
        name = media.get("name")
        name = name.strip()[:500] if isinstance(name, str) and name.strip() else "file"
        part = {"kind": "file", "name": name, "media": path}
        size = media.get("size")
        if isinstance(size, int) and not isinstance(size, bool) and size >= 0:
            part["size"] = size
        if "." in name:
            ext = name.rsplit(".", 1)[-1].strip().lower()
            if 0 < len(ext) <= 20:
                part["ext"] = ext
        return part
    if kind in ("voice", "audio"):
        part = {"kind": "audio", "media": path}
        duration = _positive_int(media.get("duration_ms"))
        if duration:
            part["duration_ms"] = duration
        return part
    if kind == "video":
        part = {"kind": "video", "media": path}
        duration = _positive_int(media.get("duration_ms"))
        if duration:
            part["duration_ms"] = duration
        if media.get("cover"):
            poster = {"media": path + "?cover=1"}
            width, height = _positive_int(media.get("cover_width")), _positive_int(media.get("cover_height"))
            if width and height:
                poster["width"], poster["height"] = width, height
            part["poster"] = poster
        return part
    return None


def _keep_recalled(c):
    """Whether recalled messages keep their retained body (advanced setting keep_recalled_messages)."""
    return getattr(c, "keep_recalled_messages", False) is True


def _recalled_notice(c):
    return RECALLED_NOTICES.get(getattr(c, "locale", None), RECALLED_NOTICES["zh-Hans"])


def _preview(c, row):
    if row.get("recalled") and not _keep_recalled(c):
        return _recalled_notice(c)
    return (row.get("text") or "").replace("\n", " ")[:200]


def emoji_text(key):
    """The static glyph for a message emoji marker, else the bracketed key. Localized labels stay in the picker."""
    return EMOJI.get(key, "[%s]" % key)


MARKS = ("bold", "italic", "underline", "strike", "code")
BLOCKS = ("paragraph", "heading1", "heading2", "heading3", "quote", "code", "list_item")


def _part_context(raw):
    out = {}
    block = raw.get("block")
    if block in BLOCKS:
        out["block"] = block
    block_id = raw.get("block_id")
    if isinstance(block_id, str) and 0 < len(block_id) <= 200:
        out["block_id"] = block_id
    listing = raw.get("list")
    if isinstance(listing, dict) and isinstance(listing.get("ordered"), bool):
        level = listing.get("level", 0)
        if isinstance(level, int) and not isinstance(level, bool) and 0 <= level <= 8:
            item = {"ordered": listing["ordered"], "level": level}
            start = listing.get("start")
            if isinstance(start, int) and not isinstance(start, bool) and start >= 0:
                item["start"] = start
            out["list"] = item
    return out


def _stored_parts(row, stored):
    """Stored POST parts as protocol Parts, mapping internal image placeholders to the message's media route."""
    if not isinstance(stored, list):
        return []
    media = row["media"]
    out, used, translated = [], set(), False
    for raw in stored:
        if len(out) >= 400:
            break
        if not isinstance(raw, dict):
            continue
        kind = raw.get("kind")
        before = len(out)
        if kind == "text":
            value = raw.get("text")
            if not isinstance(value, str):
                continue
            part = {"kind": "text", "text": value[:20000]}
            marks = raw.get("marks")
            if isinstance(marks, list):
                filtered = []
                for mark in marks:
                    if mark in MARKS and mark not in filtered:
                        filtered.append(mark)
                if filtered:
                    part["marks"] = filtered[:5]
            url = raw.get("url")
            if isinstance(url, str) and 0 < len(url) <= 2000 and _safe_http_url(url):
                part["url"] = url
            part.update(_part_context(raw))
            out.append(part)
        elif kind == "mention":
            value = raw.get("text")
            if not isinstance(value, str):
                continue
            part = {"kind": "mention", "text": value[:200]}
            user_id = raw.get("user_id")
            if isinstance(user_id, str) and 0 < len(user_id) <= 200:
                part["user_id"] = user_id
            if raw.get("all") is True:
                part["all"] = True
            part.update(_part_context(raw))
            out.append(part)
        elif kind == "link":
            value, url = raw.get("text"), raw.get("url")
            if (isinstance(value, str) and isinstance(url, str) and 0 < len(url) <= 2000
                    and _safe_http_url(url)):
                part = {"kind": "link", "text": value[:2000], "url": url}
                part.update(_part_context(raw))
                out.append(part)
            elif isinstance(value, str) and value:
                part = {"kind": "text", "text": value[:20000]}
                part.update(_part_context(raw))
                out.append(part)
        elif kind == "emoji":
            key = raw.get("key")
            if not isinstance(key, str) or not (1 <= len(key) <= 100):
                continue
            label = raw.get("text")
            if not isinstance(label, str) or not label:
                label = emoji_text(key)
            part = {"kind": "emoji", "key": key, "text": label[:100]}
            part.update(_part_context(raw))
            out.append(part)
        elif kind == "code":
            value = raw.get("text")
            if not isinstance(value, str):
                continue
            part = {"kind": "code", "text": value[:20000]}
            language = raw.get("language")
            if isinstance(language, str) and 0 < len(language) <= 40:
                part["language"] = language
            out.append(part)
        elif kind == "divider":
            out.append({"kind": "divider"})
        elif kind == "image":
            index = raw.get("media_index")
            if isinstance(index, bool) or not isinstance(index, int) or not (0 <= index < len(media)):
                continue
            entry = media[index]
            if not isinstance(entry, dict) or not entry.get("key") or entry.get("kind") not in ("image", "sticker"):
                continue
            part = {"kind": "image", "media": "messages/%s/media/%d" % (quote(row["id"], safe=""), index)}
            width, height = raw.get("width"), raw.get("height")
            if (isinstance(width, int) and not isinstance(width, bool) and width >= 0
                    and isinstance(height, int) and not isinstance(height, bool) and height >= 0):
                part["width"], part["height"] = width, height
            out.append(part)
            used.add(index)
        elif isinstance(raw.get("text"), str) and raw["text"]:
            out.append({"kind": "text", "text": raw["text"][:20000]})
        if len(out) > before:
            translated = True
    if not translated:
        return []
    for index, entry in enumerate(media[:90]):
        if len(out) >= 400:
            break
        if index in used or not isinstance(entry, dict) or not entry.get("key"):
            continue
        if entry.get("kind") in ("image", "sticker"):
            out.append({"kind": entry["kind"],
                        "media": "messages/%s/media/%d" % (quote(row["id"], safe=""), index)})
    return out[:400]


def quick_reactions(c):
    """The account's most-used reaction keys, falling back to the static list."""
    lookup = getattr(c.backend, "quick_reactions", None)
    if callable(lookup):
        try:
            keys = lookup()
        except Exception:
            keys = None
        out = []
        for key in keys if isinstance(keys, (list, tuple)) else []:
            if isinstance(key, str) and EMOJI_KEY.fullmatch(key) and key not in out:
                out.append(key)
                if len(out) >= 12:
                    break
        if out:
            return {"keys": out}
    return {"keys": list(EMOJI)[:6]}


def emoji_catalogue(c):
    """The account's emoji catalogue with groups, falling back to the static map."""
    lookup = getattr(c.backend, "emoji_catalogue", None)
    if callable(lookup):
        try:
            data = lookup()
        except Exception:
            data = None
        if isinstance(data, dict):
            emojis = {}
            raw = data.get("emojis")
            for key, item in list(raw.items())[:500] if isinstance(raw, dict) else []:
                if not isinstance(key, str) or not EMOJI_KEY.fullmatch(key):
                    continue
                label = item.get("label") if isinstance(item, dict) else None
                emojis[key] = {"label": label if isinstance(label, str) and label else key}
            groups = []
            raw_groups = data.get("groups")
            for group in raw_groups[:30] if isinstance(raw_groups, list) else []:
                if not isinstance(group, dict):
                    continue
                title = group.get("title")
                entries = group.get("keys")
                keys = []
                for key in entries if isinstance(entries, list) else []:
                    if isinstance(key, str) and key in emojis and key not in keys:
                        keys.append(key)
                        if len(keys) >= 200:
                            break
                if keys and isinstance(title, str) and title:
                    groups.append({"title": title[:80], "keys": keys})
            if emojis and groups:
                return {"emojis": emojis, "groups": groups}
    return {"emojis": {k: {"label": v} for k, v in EMOJI.items()},
            "groups": [{"title": "常用表情", "keys": list(EMOJI)}]}


def message(c, row, extra):
    recalled = bool(row.get("recalled"))
    keep = _keep_recalled(c)
    parts, plain = [], ""
    if not recalled or keep:
        text = row["text"]
        if extra.get("inline") and text.count("[表情]") == len(extra["inline"]):
            keys = iter(extra["inline"])
            text = re.sub(r"\[表情\]", lambda _: "[表情:%s]" % next(keys), text)
        plain = MARKER.sub(lambda m: emoji_text(m[1]), text)
        try:
            stored = row["parts"]
        except (KeyError, IndexError):
            stored = []
        parts = _stored_parts(row, stored) if row["type"] == "POST" and stored else []
        if not parts:
            offset = 0
            for match in MARKER.finditer(text):
                if len(parts) >= 400:
                    break
                if offset < match.start():
                    parts.append({"kind": "text", "text": text[offset:match.start()]})
                parts.append({"kind": "emoji", "key": match[1], "text": emoji_text(match[1])})
                offset = match.end()
            if offset < len(text):
                parts.append({"kind": "text", "text": text[offset:]})
            for i, media in enumerate(row["media"][:90]):
                if media.get("key"):
                    part = _media_part(row, i, media)
                    if part:
                        parts.append(part)
    system = row["type"] == "SYSTEM"
    result = {"id": row["id"], "position": str(max(0, row["position"])), "created_at": rfc3339(row["at"]),
              "sender": {"name": row["sender_name"][:200], "id": row["sender"], "kind": "system" if system else "user"},
              "text": plain, "parts": parts, "mine": row["mine"], "can_reply": not system, "can_react": not system}
    if recalled:
        result["recalled"] = True
    if extra.get("reactions"):
        result["reactions"] = [{"key": k, "count": n, "mine": k in extra.get("mine", [])}
                               for k, n in list(extra["reactions"].items())[:100]]
    parent = c._same_chat_message(row["chat"], row["parent"] or row["root"])
    if parent and parent["id"] != row["id"]:
        quoted = {"id": parent["id"], "sender_name": parent["sender_name"][:200]}
        retained = (parent.get("text") or "").replace("\n", " ")[:200]
        if parent.get("recalled"):
            if keep and retained:
                quoted.update({"summary": retained, "recalled": True})
            else:
                quoted["summary"] = _recalled_notice(c)
        else:
            quoted["summary"] = retained
        result["reply_to"] = quoted
    return result


def conversations(c, q):
    offset = number(q.get("cursor") or "0")
    limit = min(100, max(1, number(q.get("limit") or "50")))
    rows = c.store.chat_page(offset, limit + 1)
    out = {"account": "", "conversations": []}
    for chat in rows[:limit]:
        latest = c.store.messages(chat["id"], 0, 1)
        last = latest[0] if latest else {}
        out["conversations"].append({
            "id": chat["id"], "name": _title(chat)[:200], "kind": "direct" if chat["kind"] == "dm" else "group",
            "preview": _preview(c, last), "preview_mine": bool(last.get("mine")),
            "updated_at": rfc3339(chat["last_at"]), "unread": max(0, int(chat.get("unread") or 0)),
            "muted": chat["mute"] == "muted"})
    if len(rows) > limit:
        out["next_cursor"] = str(offset + limit)
    return out


def timeline(c, chat, q):
    limit = min(50, max(1, number(q.get("limit") or "50")))
    newest = c.store.newest_position(chat)
    if newest <= 0:
        newest = int((c.backend.chat_info(chat) or {}).get("last_position") or 0)
    end = min(newest + 1, number(q["before"]) if q.get("before") else newest + 1)
    if q.get("around"):
        end = min(end, number(q["around"]) + limit // 2 + 1)
    first = max(1, end - limit)
    if q.get("after"):
        first = number(q["after"]) + 1
        end = min(end, first + limit)
    if first < end:
        with c._history_lock:
            c._history(chat, end, end - first)
    rows = [m for m in c.store.messages(chat, end, limit) if first <= m["position"] < end]
    meta = c._message_emotions(chat, [m["id"] for m in rows], True) if rows else {}
    out = {"account": "", "messages": [message(c, m, meta.get(m["id"], {})) for m in rows],
           "has_older": first > 1, "has_newer": end <= newest}
    if first > 1:
        out["older_cursor"] = str(first)
    if end <= newest:
        out["newer_cursor"] = str(end - 1)
    return out


def attachment(q, data):
    name, kind = q.get("name", ""), q.get("kind")
    if (kind not in ("image", "file") or not data or not name.strip() or len(name.encode()) > 255
            or name in (".", "..") or re.search(r"[/\\\x00-\x1f\x7f]", name)):
        raise Problem()
    mime = mimetypes.guess_type(name)[0] or "application/octet-stream"
    if kind == "image":
        found = outbound.image_type(data)
        if not found or len(data) > outbound.IMAGE_MOST:
            raise Problem()
        mime = found[0]
    return {"kind": kind, "name": name, "data": data, "size": len(data), "mime": mime}


def send(c, chat, params, data=None):
    client = params.get("client_id")
    if not isinstance(client, str) or not re.fullmatch(r"[a-z0-9_-]{1,100}", client):
        raise Problem()
    if params.get("expect_user") and params["expect_user"] != c._account_id:
        raise Problem(409, "account_changed")
    if any(params.get(k) for k in ("mode", "prepared", "mentions")):
        raise Problem(501, "unsupported")
    thread = False
    if data is None:
        if params.get("thread"):
            raise Problem(501, "unsupported")
    elif params.get("thread"):
        value = params["thread"].lower()
        if value in ("1", "true"):
            thread = True
        elif value not in ("0", "false"):
            raise Problem()
    parent = params.get("reply_to") or None
    if parent:
        target = c._same_chat_message(chat, parent)
        if not target or target["type"] == "SYSTEM" or target["id"] != parent:
            raise Problem()
    elif thread:
        raise Problem()
    text = params.get("text")
    if data is None and (not isinstance(text, str) or not text.strip() or len(text) > 4000 or "\0" in text):
        raise Problem()
    item = attachment(params, data) if data is not None else None
    digest = hashlib.sha256(json.dumps([chat, params], sort_keys=True).encode() + (data or b"")).hexdigest()
    key = "messaging:" + client
    claimed, previous = c.store.claim_send(key)
    if not claimed:
        if not previous:
            raise Problem(409, "result_unknown")
        saved = json.loads(previous)
        if saved["digest"] != digest:
            raise Problem(409, "invalid_params")
        return {"message_id": saved["id"]}
    try:
        if item:
            uploaded = c.backend.upload(item)
            # Attachments quote the target in the main chat stream unless thread=true puts them in its thread.
            mid = (c.backend.send_media(chat, uploaded, parent, reply_in_thread=thread)
                   if parent else c.backend.send_media(chat, uploaded, None))
        else:
            mid = c.backend.send(chat, text, parent, reply_in_thread=False, plain_reply_to=parent)
    except Exception:
        raise Problem(502, "result_unknown") from None
    if not mid:
        raise Problem(502, "result_unknown")
    c.store.finish_send(key, json.dumps({"digest": digest, "id": str(mid)}))
    c._dirty.set()
    return {"message_id": str(mid)}


def dispatch(c, method, path, q, body):
    if method == "GET" and path == "status":
        return {"configured": True, "connected": c._link_up, "signed_in": c._signed_in}
    if not c._signed_in or not c._account_id:
        raise Problem(401, "not_signed_in")
    if q.get("account") or c.store.get_meta("messaging_owner") != c._account_id:
        raise Problem(409, "account_changed")
    if method == "GET":
        if path == "me":
            return {"account": "", "user_id": c._account_id}
        if path == "conversations":
            return conversations(c, q)
        if path == "reactions/quick":
            return quick_reactions(c)
        if path == "emojis":
            return emoji_catalogue(c)
        if path == "documents":
            raw_url = q.get("url") or ""
            if not raw_url:
                raise Problem(400, "invalid_params")
            return docs.to_messaging_document(c.read_document(raw_url))
        match = re.fullmatch(r"media/doc/([^/]+)", path)
        if match:
            token = match.group(1)
            return c.download_doc_image(token, q.get("document") or "", q.get("block") or "",
                                        q.get("origin") or "", kind=q.get("kind") or "docx")
    match = re.fullmatch(r"conversations/([^/]+)/(messages|attachments)", path)
    if match:
        chat, op = match.groups()
        if not c.store.chat(chat):
            raise Problem(404, "not_found")
        if method == "GET" and op == "messages":
            return timeline(c, chat, q)
        if method == "POST":
            verify_destination(c, chat)
            return send(c, chat, q, body) if op == "attachments" else send(c, chat, payload(body))
    match = re.fullmatch(r"messages/([^/]+)(?:/(reactions|media/([0-9]+)))?", path)
    if match:
        mid, op, index = match.groups()
        row = c.store.message(mid)
        if not row:
            raise Problem(404, "not_found")
        if method == "GET" and not op:
            meta = c._message_emotions(row["chat"], [mid], True)
            return {"account": "", "message": message(c, row, meta.get(mid, {}))}
        if method == "GET" and index is not None:
            if row.get("recalled") and not _keep_recalled(c):
                raise Problem(404, "not_found")
            i = number(index)
            if i >= len(row["media"]) or not row["media"][i].get("key"):
                raise Problem(404, "not_found")
            media = row["media"][i]
            if q.get("cover") == "1":
                key = media.get("cover")
                if not key:
                    raise Problem(404, "not_found")
                _, data = c.backend.download(mid, row["chat"], key, ARCHIVE_MEDIA_MOST)
                found = outbound.image_type(data)
                if not found:
                    raise Problem(415, "unsupported")
                return found[0], data
            mime, data = c.backend.download(mid, row["chat"], media["key"], ARCHIVE_MEDIA_MOST)
            if media.get("kind") in ("image", "sticker"):
                found = outbound.image_type(data)
                if not found:
                    raise Problem(415, "unsupported")
                return found[0], data
            return media_mime(media.get("kind") or "", data, media.get("mime") or "", mime), data
        if method == "POST" and op == "reactions":
            change = payload(body)
            if type(change.get("remove", False)) is not bool or not isinstance(change.get("key"), str):
                raise Problem()
            verify_destination(c, row["chat"])
            args = {"chat": row["chat"], "message_id": mid, "key": change["key"], "active": not change.get("remove")}
            try:
                c._reaction_target(args)
            except RpcError:
                raise Problem() from None
            try:
                c.actions_do({"name": "larkx_react", "args": args, "request_id": "messaging-" + uuid.uuid4().hex})
            except Exception:
                raise Problem(502, "result_unknown") from None
            c._dirty.set()
            return {}
    raise Problem(501, "unsupported")


def verify_destination(c, chat):
    if (c.backend.outbound_chat(chat) or {}).get("scope") not in ("group", "owner_dm"):
        raise Problem(403, "unsupported")


def payload(raw):
    data = json.loads(raw)
    if not isinstance(data, dict):
        raise Problem()
    return data


def dispatch_lark_api(c, method, path, q):
    """Serve read-only /api/v1/lark/raw/documents/* routes for Persona's native Feishu document reader (`lark_docs`)."""
    if method != "GET":
        raise docs.DocError(404, "not_found", "route not found")
    if not c._signed_in or not c._account_id:
        raise docs.DocError(401, "AUTH_NOT_SIGNED_IN", "Feishu is not signed in")
    if path == "raw/documents/read":
        raw_url = q.get("url") or ""
        fmt = (q.get("format") or "json").strip().lower()
        if fmt not in ("json", "markdown"):
            raise docs.DocError(400, "DOCUMENT_INVALID_URL", "format must be json or markdown")
        raw_doc = c.read_document(raw_url)
        if fmt == "markdown":
            auth = raw_doc.get("authority")
            if isinstance(auth, dict) and auth.get("export") is False:
                raise docs.DocError(403, "DOCUMENT_EXPORT_FORBIDDEN", "document export is restricted")
            pm = docs.to_prosemirror_doc(raw_doc)
            out = {
                "type": pm["type"],
                "token": pm["token"],
                "title": pm["title"],
                "url": pm["url"],
                "markdown": docs.to_markdown(raw_doc, include_title=True, include_image_urls=True),
                "partial": pm["partial"],
            }
            if "authority" in pm:
                out["authority"] = pm["authority"]
            return out
        return docs.to_prosemirror_doc(raw_doc)
    if path == "raw/documents/reader/info":
        raw_doc = c.read_document(q.get("url") or "")
        out = {}
        if raw_doc.get("owner_name"):
            out["owner"] = {"name": raw_doc["owner_name"]}
        return out
    match = re.fullmatch(r"raw/documents/media/([^/]+)", path)
    if match:
        token = match.group(1)
        return c.download_doc_image(token, q.get("document") or "", q.get("block") or "",
                                    q.get("origin") or "", kind=q.get("kind") or "docx")
    raise docs.DocError(404, "not_found", "route not found")


def _messaging_doc_problem(err):
    mapping = {
        "DOCUMENT_INVALID_URL": "invalid_params",
        "DOCUMENT_FORMAT_UNSUPPORTED": "unsupported",
        "DOCUMENT_FORBIDDEN": "permission_denied",
        "DOCUMENT_NOT_FOUND": "not_found",
        "AUTH_SESSION_EXPIRED": "not_signed_in",
        "DOCUMENT_IMAGE_UNAVAILABLE": "unavailable",
        "DOCUMENT_IMAGE_TOO_LARGE": "invalid_params",
    }
    return Problem(err.status, mapping.get(err.code, "unavailable"))


def sender_dispatch(c, method, path, query, raw_body, headers):
    """The exported outbound_sender point's claim and report routes, open only to the registered extension."""
    role = headers.get("X-Persona-Role", "")
    device = headers.get("X-Persona-Device", "")
    if role != "extension" or not device.startswith("extension:"):
        raise Problem(403, "permission_denied")
    extension_id = device[len("extension:"):]
    if extension_id not in c.outbound_sender_ids():
        raise Problem(403, "permission_denied")
    if method == "GET" and path == "claim":
        try:
            wait = int(query.get("wait", "25"))
        except ValueError:
            raise Problem(400, "invalid_params") from None
        offer = c.outbound_claim(extension_id, wait)
        return {"offer": offer}
    if method == "POST" and path == "report":
        return c.outbound_report(extension_id, payload(raw_body))
    raise Problem(404, "not_found")


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass  # Request paths contain message ids and file names.

    def do_GET(self):
        lark_api = False
        try:
            if self.path == "/health" and self.command == "GET":
                return self.respond(200, "text/plain", b"ok")
            url = urlsplit(self.path)
            if url.path.startswith(SENDER_PREFIX):
                return self.handle_sender(url)
            if url.path.startswith(PREFIX):
                path = unquote(url.path[len(PREFIX):])
            elif url.path.startswith(LARK_PREFIX):
                lark_api = True
                path = unquote(url.path[len(LARK_PREFIX):])
            else:
                raise Problem(404, "not_found")
            q = {k: v[-1] for k, v in parse_qs(url.query, max_num_fields=24).items()}
            c = self.server.plugin.connector
            if not c:
                if lark_api:
                    raise docs.DocError(503, "AUTH_NOT_SIGNED_IN", "Feishu is not signed in")
                raise Problem(503, "not_signed_in")
            body = b""
            if self.command == "POST":
                if lark_api:
                    raise docs.DocError(404, "not_found", "route not found")
                if (self.headers.get("X-Persona-Role") != "full" or not self.headers.get("X-Persona-Device")
                        or self.headers.get("X-Persona-Extension")):
                    raise Problem(403, "permission_denied")
                size = number(self.headers.get("Content-Length", "0"))
                if self.headers.get("Transfer-Encoding") or size > (outbound.FILE_MOST if path.endswith("/attachments") else 65536):
                    raise Problem(413, "invalid_params")
                body = self.rfile.read(size)
                if len(body) != size:
                    raise Problem()
            with c._session_lock:
                if lark_api:
                    result = dispatch_lark_api(c, self.command, path, q)
                else:
                    try:
                        result = dispatch(c, self.command, path, q, body)
                    except docs.DocError as e:
                        raise _messaging_doc_problem(e) from None
            if isinstance(result, tuple):
                return self.respond(200, *result)
            status, data = 200, result
        except docs.DocError as e:
            status, data = e.status, {"error": {"code": e.code, "message": e.message}}
        except Problem as e:
            status, data = e.status, {"code": e.code}
        except (TypeError, ValueError):
            status, data = 400, ({"error": {"code": "DOCUMENT_INVALID_URL", "message": "invalid parameters"}}
                                 if lark_api else {"code": "invalid_params"})
        except Exception:
            status, data = 502, ({"error": {"code": "DOCUMENT_UPSTREAM_ERROR", "message": "unavailable"}}
                                 if lark_api else {"code": "unavailable"})
        self.respond(status, "application/json", json.dumps(data).encode())

    do_POST = do_GET

    def handle_sender(self, url):
        try:
            c = self.server.plugin.connector
            if not c:
                raise Problem(503, "not_signed_in")
            path = unquote(url.path[len(SENDER_PREFIX):])
            query = {k: v[-1] for k, v in parse_qs(url.query, max_num_fields=16).items()}
            body = b""
            if self.command == "POST":
                size = number(self.headers.get("Content-Length", "0"))
                if self.headers.get("Transfer-Encoding") or size > 65536:
                    raise Problem(413, "invalid_params")
                body = self.rfile.read(size)
            result = sender_dispatch(c, self.command, path, query, body, self.headers)
            self.respond(200, "application/json", json.dumps(result).encode())
        except RpcError as error:
            status = {"forbidden": 403, "not_found": 404, "conflict": 409}.get(error.code, 400)
            self.respond(status, "application/json", json.dumps({"code": error.code or "error"}).encode())
        except Problem as error:
            self.respond(error.status, "application/json",
                         json.dumps({"code": error.code}).encode())

    def respond(self, status, mime, data):
        self.send_response(status)
        self.send_header("Content-Type", mime)
        self.send_header("Content-Length", str(len(data)))
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        self.wfile.write(data)


class Server(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    daemon_threads = True

    def get_request(self):
        sock, addr = super().get_request()
        sock.settimeout(30)
        return sock, ("local", 0)


def start(plugin, path):
    server = Server(path, Handler)
    os.chmod(path, 0o600)
    server.plugin = plugin
    threading.Thread(target=server.serve_forever, daemon=True).start()
    return server
