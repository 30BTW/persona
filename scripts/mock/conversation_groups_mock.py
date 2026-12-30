"""Conversation tags and groups (#9719, #25940; docs/assistant/assistant.md "Conversation tags" and "Conversation
groups"): everyday chats that carry `tags`, and `conversation_groups` / `conversation_tag_filters` on GET
/api/v1/assistant, for the lists that draw them. Made-up chats only.

MOCK_CONVERSATION_GROUPS=1 three groups (one empty) and a manager that takes group writes; =none the same chats with no
group yet; =old a hub from before groups: only its tag filters, which clients draw without editing.
"""
import os
import threading
from urllib.parse import unquote

MODE = os.environ.get("MOCK_CONVERSATION_GROUPS", "")
HELP = ("MOCK_CONVERSATION_GROUPS=1|none|old  everyday Persona chats with tags, in three groups (=1), in none yet "
        "(=none), or on a hub from before groups that has only tag filters (=old) (#25987)")
GROUPS = [{"tag": "旅行", "color": "blue"}, {"tag": "装修", "color": "amber"}, {"tag": "读书会", "color": "teal"}]
COLORS = ["gray", "blue", "green", "amber", "orange", "pink", "purple", "teal"]
# (id, title, state, minutes ago, last words, tags)
CHATS = [
    ("trip", "京都五天行程", "idle", 14, "第三天改成岚山和嵯峨野，早上去人少。", ["旅行"]),
    ("visa", "签证材料清单", "unread", 38, "还差一张在职证明，模板放在最后了。", ["旅行", "家庭"]),
    ("hotel", "酒店比价", "working", 6, "正在比较四条附近的三家……", ["旅行"]),
    ("kitchen", "厨房橱柜报价对比", "needs_you", 52, "要不要把台面换成岩板？", ["装修"]),
    ("pipes", "水电改造要问的事", "idle", 60 * 20, "一共 9 个问题，按房间排好了。", ["装修"]),
    ("receipt", "报销单还差一张发票", "needs_you", 25, "打车的那张要重新开吗？", ["工作"]),
    ("dinner", "帮我约周五和韩梅梅吃饭", "idle", 31, "已经在日历里加好了。", ["家庭"]),
    ("checkup", "体检报告怎么看", "unread", 75, "三项偏高，都不急，下次复查时留意。", ["健康"]),
    ("notes", "整理这个季度的读书笔记", "idle", 60 * 3, "第 30 本整理好了。", []),
    ("gift", "给爸妈选生日礼物", "idle", 60 * 5, "按预算挑了三样。", ["家庭"]),
    ("weekly", "周报草稿", "idle", 60 * 9, "写好了，先给你看一版。", ["工作"]),
    ("fitness", "每周健身计划", "idle", 60 * 26, "这周跑步三次，力量两次。", ["健康"]),
    ("garden", "阳台种什么好养", "idle", 60 * 30, "朝北的话先试薄荷和绿萝。", []),
    ("english", "英语口语练习", "idle", 60 * 52, "今天练的是点餐。", []),
]


def _next_color(groups):
    taken = {g["color"] for g in groups}
    for i in range(len(COLORS)):
        color = COLORS[(i + 1) % len(COLORS)]
        if color not in taken:
            return color
    return COLORS[(len(groups) + 1) % len(COLORS)]


def _moved_tags(tags, groups, target):
    group_tags = {g["tag"] for g in groups}
    out = [tag for tag in (tags or []) if (target and tag == target) or tag not in group_tags]
    if target and target not in out:
        out.append(target)
    return out


def register(d):
    d.help(HELP)
    if not MODE:
        return
    hub = d.hub
    lock = threading.Lock()
    state = {}

    def push_assistant_machine():
        push = getattr(hub, "push_machine", None)
        if callable(push):
            push(hub.ASSISTANT_CONFIG.get("machine_id", "server"))

    def seed():
        main = hub.ASSISTANT_CONFIG["main"]
        kept = [s for s in hub.ASSISTANT if s["session_id"] == main]
        rows = []
        for name, title, st, minutes, last, tags in CHATS:
            s = hub.assistant_sess("groups-" + name, title, minutes, last)
            s.update(origin="user", state=st, status=hub.STATUS_OF_STATE[st],
                     pending_interactions=1 if st == "needs_you" else 0)
            if st in ("unread", "working"):
                s["seen_at"] = None
            if tags:
                s["tags"] = list(tags)
            rows.append(s)
        with lock:
            hub.ASSISTANT[:] = kept + rows
            state["groups"] = [] if MODE == "none" else [dict(g) for g in GROUPS]
            state["pins"] = [{"conversation_id": "groups-fitness", "machine_id": "server"}]
        push_assistant_machine()

    seed()
    before = hub.assistant_state

    def assistant_state(space="", archived=False):
        out = before(space, archived)
        if space:
            return out
        with lock:
            out["pinned_conversations"] = [dict(p) for p in state["pins"]]
            out["conversation_pins_supported"] = True
            out["conversation_pins_orthogonal"] = True
            out["conversation_tag_filters"] = ["旅行", "装修"] if MODE == "old" else None
            if MODE != "old":
                out["conversation_groups"] = [dict(g) for g in state["groups"]]
                out["conversation_groups_conditional"] = True
        return out

    def find_chat(sid):
        for row in hub.ASSISTANT:
            if row.get("session_id") == sid:
                return row
        return None

    def reject_if_read_only(h):
        check = getattr(hub, "is_read_only", None)
        if callable(check) and check(h):
            h.send_json({"error": "full credentials required", "code": "forbidden"}, 403)
            return True
        return False

    def move_group(h, req):
        if reject_if_read_only(h):
            return
        if MODE == "old":
            return h.send_json({"error": "conversation groups not supported"}, 404)
        sid = unquote(req.match["id"])
        try:
            body = req.json() or {}
        except ValueError:
            return h.send_json({"error": "invalid json"}, 400)
        if not isinstance(body, dict):
            return h.send_json({"error": "invalid body"}, 400)
        target = (body.get("group") or "").strip()
        expected = body.get("expected_conversation_groups")
        with lock:
            if expected is not None and expected != state["groups"]:
                return h.send_json({"error": "conversation groups changed"}, 409)
            row = find_chat(sid)
            if row is None or sid == hub.ASSISTANT_CONFIG["main"]:
                return h.send_json({"error": "conversation not editable"}, 400)
            prev_groups = [dict(g) for g in state["groups"]]
            prev_tags = list(row.get("tags") or [])
            prev_pins = [dict(p) for p in state["pins"]]
            if target and not any(g["tag"] == target for g in state["groups"]):
                color = body.get("color") or _next_color(state["groups"])
                state["groups"].append({"tag": target, "color": color})
            next_tags = _moved_tags(row.get("tags"), state["groups"], target)
            if next_tags:
                row["tags"] = next_tags
            else:
                row.pop("tags", None)
            if target:
                state["pins"] = [p for p in state["pins"] if p["conversation_id"] != sid]
            changed = (state["groups"] != prev_groups or next_tags != prev_tags or state["pins"] != prev_pins)
            machine_id = row.get("machine_id", "server")
        if changed:
            push = getattr(hub, "push_machine", None)
            if callable(push):
                push(machine_id)
        return h.send_json({"ok": True, "changed": changed})

    def pin_chat(h, req):
        if reject_if_read_only(h):
            return
        sid = unquote(req.match["id"])
        with lock:
            row = find_chat(sid)
            if row is None or sid == hub.ASSISTANT_CONFIG["main"]:
                return h.send_json({"error": "conversation not editable"}, 400)
            prev_tags = list(row.get("tags") or [])
            prev_pins = [dict(p) for p in state["pins"]]
            if not any(p["conversation_id"] == sid for p in state["pins"]):
                state["pins"].insert(0, {"conversation_id": sid, "machine_id": row.get("machine_id", "server")})
            if MODE != "old":
                next_tags = _moved_tags(row.get("tags"), state["groups"], "")
                if next_tags:
                    row["tags"] = next_tags
                else:
                    row.pop("tags", None)
            changed = (state["pins"] != prev_pins or list(row.get("tags") or []) != prev_tags)
            machine_id = row.get("machine_id", "server")
        if changed:
            push = getattr(hub, "push_machine", None)
            if callable(push):
                push(machine_id)
        return h.send_json({"conversation_id": sid, "pinned": True, "changed": changed})

    def unpin_chat(h, req):
        if reject_if_read_only(h):
            return
        sid = unquote(req.match["id"])
        with lock:
            before_count = len(state["pins"])
            state["pins"] = [p for p in state["pins"] if p["conversation_id"] != sid]
            changed = len(state["pins"]) != before_count
        return h.send_json({"conversation_id": sid, "pinned": False, "changed": changed})

    hub.assistant_state = assistant_state
    d.route("PUT", r"/api/v1/assistant/conversations/(?P<id>[^/]+)/group", move_group)
    d.route("POST", r"/api/v1/assistant/conversations/(?P<id>[^/]+)/pin", pin_chat)
    d.route("DELETE", r"/api/v1/assistant/conversations/(?P<id>[^/]+)/pin", unpin_chat)
    d.on_reset(seed)
