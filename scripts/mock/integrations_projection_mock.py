"""The mixed-manager Integrations & Capabilities rollout, with wire examples shared with server and Web tests."""
from collections import Counter
import json
import os
from pathlib import Path
from urllib.parse import unquote

BASE = "/api/v1/assistant/integrations"
CAPABILITIES_BASE = "/api/v1/assistant/capabilities"
FIXTURES = Path(__file__).resolve().parents[2] / "spec/fixtures/integrations-projection"
CAPABILITIES_FIXTURES = Path(__file__).resolve().parents[2] / "spec/fixtures/capabilities-catalog"
# Manager id: display name, projection v1 support, capabilities catalog v1 support, effective Labs setting
MATRIX = {
    "assistant": ("Graduated", True, True, True),
    "m-3fa21c": ("Projection, Labs off", True, False, False),
    "m-9b1001": ("Legacy, Labs on", False, False, True),
    "m-9b1002": ("Legacy, Labs off", False, False, False),
}

STANDARD_CATEGORIES = (
    ("channels", "channels", {"en": "Channels & Messaging", "zh-Hans": "渠道与消息", "ja": "チャンネルとメッセージ"}),
    ("data", "archive", {"en": "Services & Data", "zh-Hans": "外部服务与数据", "ja": "外部サービスとデータ"}),
    ("apps", "byApp", {"en": "Apps & Workspaces", "zh-Hans": "应用与工作区", "ja": "アプリとワークスペース"}),
    ("skills_tools", "skills", {"en": "Skills & Tools", "zh-Hans": "技能与工具", "ja": "スキルとツール"}),
    ("voice_media", "recording", {"en": "Voice & Media", "zh-Hans": "语音与多媒体", "ja": "音声とメディア"}),
    ("models_engines", "model", {"en": "Models & Engines", "zh-Hans": "模型与引擎", "ja": "モデルとエンジン"}),
    ("appearance", "lightMode", {"en": "Themes & Appearance", "zh-Hans": "主题与外观", "ja": "テーマと外観"}),
    ("devices_infra", "machine", {"en": "Devices & Infrastructure", "zh-Hans": "设备与基础设施", "ja": "デバイスとインフラ"}),
    ("governance_ops", "diagnostics", {"en": "Governance & Ops", "zh-Hans": "权限与系统诊断", "ja": "ガバナンスと運用"}),
)

CUSTOM_CATEGORY_LABELS = {
    "study-notes": {"en": "Study notes", "zh-Hans": "学习笔记", "ja": "学習ノート"},
}


def resolve_lang(raw):
    tag = (raw or "").strip().lower().replace("_", "-")
    if tag.startswith("zh"):
        return "zh-Hans"
    if tag.startswith("ja"):
        return "ja"
    return "en"


def with_owner(value, manager):
    if isinstance(value, list):
        return [with_owner(item, manager) for item in value]
    if isinstance(value, dict):
        return {key: dict(item, manager=manager) if key == "ref" else with_owner(item, manager)
                for key, item in value.items()}
    return value


def build_capability_items():
    """Combines shared capability fixtures with rich built-in & extension catalog samples for visual verification."""
    views = json.loads((CAPABILITIES_FIXTURES / "views.json").read_text(encoding="utf-8"))["cases"]
    fixture_items = views[0]["expected"]["catalog"]["items"]
    samples = [
        # Featured channels & services
        {
            "ref": {"manager": "assistant", "kind": "service", "id": "feishu-bot"},
            "name": "Feishu / Lark",
            "origin": "builtin_service",
            "categories": ["channels"],
            "tier": "featured",
            "availability": {"state": "available"},
            "module_lifecycle": {
                "module_id": "lark", "enabled": True, "loaded": True, "compiled": True,
                "restart_required": False, "hot_reload": False,
            },
        },
        {
            "ref": {"manager": "assistant", "kind": "extension", "id": "imessage"},
            "name": "Messages (iMessage)",
            "origin": "builtin_extension",
            "categories": ["channels"],
            "tier": "featured",
            "availability": {"state": "available"},
            "module_lifecycle": {
                "module_id": "imessage", "enabled": True, "loaded": True, "compiled": True,
                "restart_required": False, "hot_reload": False,
            },
        },
        {
            "ref": {"manager": "assistant", "kind": "service", "id": "mail"},
            "name": "Mail",
            "origin": "builtin_service",
            "categories": ["data"],
            "tier": "featured",
            "availability": {"state": "module_off"},
            "module_lifecycle": {
                "module_id": "mail", "enabled": False, "loaded": False, "compiled": True,
                "restart_required": False, "hot_reload": False,
            },
        },
        {
            "ref": {"manager": "assistant", "kind": "connector", "id": "github"},
            "name": "GitHub",
            "origin": "standalone_connector",
            "categories": ["data"],
            "tier": "featured",
            "availability": {"state": "needs_setup", "reason": "not_configured"},
            "module_lifecycle": {
                "module_id": "github", "enabled": True, "loaded": True, "compiled": True,
                "restart_required": False, "hot_reload": False,
            },
        },
        # Featured built-in apps & voice
        {
            "ref": {"manager": "assistant", "kind": "builtin_module", "id": "briefing"},
            "name": "Daily briefing",
            "origin": "builtin_module",
            "categories": ["apps"],
            "tier": "featured",
            "availability": {"state": "available"},
            "module_lifecycle": {
                "module_id": "briefing", "enabled": True, "loaded": True, "compiled": True,
                "restart_required": False, "hot_reload": True,
            },
        },
        {
            "ref": {"manager": "assistant", "kind": "builtin_module", "id": "recording"},
            "name": "Meeting recording",
            "origin": "builtin_module",
            "categories": ["apps", "voice_media"],
            "tier": "featured",
            "availability": {"state": "available"},
            "module_lifecycle": {
                "module_id": "recording", "enabled": True, "loaded": True, "compiled": True,
                "restart_required": False, "hot_reload": False,
            },
        },
        {
            "ref": {"manager": "assistant", "kind": "builtin_module", "id": "personal-todos"},
            "name": "Personal to-dos",
            "origin": "builtin_module",
            "categories": ["apps"],
            "tier": "featured",
            "availability": {"state": "available"},
            "module_lifecycle": {
                "module_id": "personal-todos", "enabled": True, "loaded": True, "compiled": True,
                "restart_required": False, "hot_reload": True,
            },
        },
        {
            "ref": {"manager": "assistant", "kind": "builtin_module", "id": "office"},
            "name": "Office files",
            "origin": "builtin_module",
            "categories": ["skills_tools"],
            "tier": "featured",
            "availability": {"state": "available"},
            "module_lifecycle": {
                "module_id": "office", "enabled": True, "loaded": True, "compiled": True,
                "restart_required": False, "hot_reload": False,
            },
        },
        {
            "ref": {"manager": "assistant", "kind": "extension", "id": "voice"},
            "name": "Full-duplex voice",
            "origin": "builtin_extension",
            "categories": ["voice_media", "channels"],
            "tier": "featured",
            "availability": {"state": "available"},
            "module_lifecycle": {
                "module_id": "voice", "enabled": True, "loaded": True, "compiled": True,
                "restart_required": False, "hot_reload": False,
            },
        },
        {
            "ref": {"manager": "assistant", "kind": "extension", "id": "iphone"},
            "name": "iPhone control",
            "origin": "builtin_extension",
            "categories": ["devices_infra"],
            "tier": "featured",
            "availability": {"state": "available"},
            "module_lifecycle": {
                "module_id": "phone-extra", "enabled": True, "loaded": True, "compiled": True,
                "restart_required": False, "hot_reload": False,
            },
        },
        # Installed marketplace extensions (including custom category + attention state)
        {
            "ref": {"manager": "assistant", "kind": "extension", "id": "nord-theme"},
            "name": "Nord Theme",
            "description": "Arctic color palette for light and dark surfaces.",
            "origin": "installed_extension",
            "categories": ["appearance"],
            "tier": "featured",
            "availability": {"state": "disabled"},
        },
        # Advanced built-in system capabilities (folded in default All view)
        {
            "ref": {"manager": "assistant", "kind": "extension", "id": "cache-monitor"},
            "name": "Cache Monitor",
            "origin": "builtin_extension",
            "categories": ["governance_ops"],
            "tier": "advanced",
            "availability": {"state": "available"},
            "module_lifecycle": {
                "module_id": "cache-monitor", "enabled": True, "loaded": True, "compiled": True,
                "restart_required": False, "hot_reload": False,
            },
        },
        {
            "ref": {"manager": "assistant", "kind": "extension", "id": "volc"},
            "name": "Volc",
            "origin": "builtin_extension",
            "categories": ["voice_media"],
            "tier": "advanced",
            "availability": {"state": "available"},
            "module_lifecycle": {
                "module_id": "volc", "enabled": True, "loaded": True, "compiled": True,
                "restart_required": False, "hot_reload": False,
            },
        },
        {
            "ref": {"manager": "assistant", "kind": "builtin_module", "id": "engines-extra"},
            "name": "Engines Extra",
            "origin": "builtin_module",
            "categories": ["models_engines"],
            "tier": "advanced",
            "availability": {"state": "module_off"},
            "module_lifecycle": {
                "module_id": "engines-extra", "enabled": False, "loaded": False, "compiled": True,
                "restart_required": False, "hot_reload": False,
            },
        },
        {
            "ref": {"manager": "assistant", "kind": "builtin_module", "id": "second-opinion"},
            "name": "Plan & decision second opinion",
            "origin": "builtin_module",
            "categories": ["skills_tools"],
            "tier": "advanced",
            "availability": {"state": "available"},
            "module_lifecycle": {
                "module_id": "second-opinion", "enabled": True, "loaded": True, "compiled": True,
                "restart_required": False, "hot_reload": True,
            },
        },
    ]
    by_key = {}
    for item in [*fixture_items, *samples]:
        key = (item["ref"]["kind"], item["ref"]["id"])
        by_key[key] = item
    return list(by_key.values())


def build_categories_meta(items, lang):
    counts = Counter(cat for item in items for cat in item.get("categories", []))
    categories = []
    known_ids = set()
    for order, (cat_id, icon, labels) in enumerate(STANDARD_CATEGORIES):
        known_ids.add(cat_id)
        categories.append({
            "id": cat_id,
            "label": labels.get(lang, labels["en"]),
            "order": order,
            "count": counts[cat_id],
            "icon": icon,
        })
    for extra_id in sorted(cat_id for cat_id in counts if cat_id not in known_ids):
        labels = CUSTOM_CATEGORY_LABELS.get(extra_id)
        label = labels.get(lang, labels["en"]) if labels else extra_id.replace("-", " ").replace("_", " ").capitalize()
        categories.append({
            "id": extra_id,
            "label": label,
            "order": len(categories),
            "count": counts[extra_id],
            "icon": "unknown_custom_icon" if extra_id == "study-notes" else None,
        })
        if categories[-1]["icon"] is None:
            del categories[-1]["icon"]
    return categories


def register(d):
    d.help("MOCK_INTEGRATIONS_MATRIX=1  four online managers spanning capabilities catalog v1, projection v1, and legacy")
    hub = d.hub
    if os.environ.get("MOCK_INTEGRATIONS_MATRIX") != "1" or not hub._stamps():
        return
    cases = [case["expected"] for filename in ("builtin-details.json", "views.json")
             for case in json.loads((FIXTURES / filename).read_text(encoding="utf-8"))["cases"]]
    details = {}
    for case in cases:
        if "detail" in case and case["detail"]["item"]["ref"]["id"] != "bridge":
            detail = case["detail"]
            ref = detail["item"]["ref"]
            details[ref["kind"], ref["id"]] = detail
    # WeChat uses the existing channel settings fixture, whose routing values follow each manager's Labs setting.
    if hub.CHANNELS_MODE:
        ref = {"kind": "channel", "id": "wechat"}
        available = {"state": "available"}
        details["channel", "wechat"] = {
            "item": {"ref": ref, "name": "WeChat", "origin": "standalone_channel",
                     "availability": available, "capabilities": ["channels"]},
            "sections": [{"kind": "conversation_and_push", "ref": ref, "availability": available, "edit": "settings"}],
            "availability": [],
        }
    aliases = {("connector", id): (kind, id) for kind, id in (("extension", "imessage"), ("service", "lark"), ("service", "mail"))}

    capability_items = build_capability_items()
    capability_by_key = {(item["ref"]["kind"], item["ref"]["id"]): item for item in capability_items}

    def detail_for(key, manager):
        detail = with_owner(details[key], manager)
        if key == ("channel", "wechat"):
            detail["item"]["name"] = "WeChat" if manager == "assistant" else "Work WeChat"
        return detail

    def seed():
        entries = {entry["id"]: entry for entry in hub.MANAGERS["list"]}
        for manager, (name, projection, cap_catalog, labs) in MATRIX.items():
            if manager not in entries:
                entries[manager] = {"id": manager, "name": name, "online": True}
                hub.MANAGERS["list"].append(entries[manager])
            if projection:
                entries[manager]["integrations_projection_v1"] = True
            if cap_catalog:
                entries[manager]["capabilities_catalog_v1"] = True
            hub.MANAGER_INTEGRATIONS_V2[manager] = labs

    def read(h, req):
        selection = hub.other_manager(h)
        if selection and selection[1]:
            return h.send_json(*selection[1])
        manager = selection[0] if selection else hub.MANAGERS["default"]
        entry = next(entry for entry in hub.MANAGERS["list"] if entry["id"] == manager)
        if not entry.get("integrations_projection_v1"):
            return h.send_json({"error": "Not Found"}, 404, add_error_code=False)
        if hub.is_read_only(h):
            return h.send_json({"error": "Forbidden"}, 403)
        if req.path == BASE:
            items = [detail_for(key, manager)["item"] for key in details]
            counts = Counter(cap for item in items for cap in item["capabilities"])
            return h.send_json({"items": items, "availability": [],
                                "counts": {"all": len(items), **{key: counts[key] for key in ("channels", "data", "tools")}}})
        key = tuple(map(unquote, req.match.groups()))
        canonical = aliases.get(key, key)
        if canonical not in details:
            return h.send_json({"error": "Not Found"}, 404, add_error_code=False)
        return h.send_json(detail_for(canonical, manager))

    def read_capabilities(h, req):
        selection = hub.other_manager(h)
        if selection and selection[1]:
            return h.send_json(*selection[1])
        manager = selection[0] if selection else hub.MANAGERS["default"]
        entry = next(entry for entry in hub.MANAGERS["list"] if entry["id"] == manager)
        if not entry.get("capabilities_catalog_v1"):
            return h.send_json({"error": "Not Found"}, 404, add_error_code=False)
        if hub.is_read_only(h):
            return h.send_json({"error": "Forbidden"}, 403)
        lang = resolve_lang((req.query.get("lang") or [""])[0] or h.headers.get("Accept-Language"))
        if req.path == CAPABILITIES_BASE:
            items = [with_owner(item, manager) for item in capability_items]
            categories = build_categories_meta(items, lang)
            return h.send_json({"categories": categories, "items": items, "total": len(items)})
        key = tuple(map(unquote, req.match.groups()))
        canonical = aliases.get(key, key)
        item = capability_by_key.get(canonical)
        if item is None:
            return h.send_json({"error": "Not Found"}, 404, add_error_code=False)
        return h.send_json({"item": with_owner(item, manager), "sections": []})

    def graduated(h, req):
        manager = h.headers.get("X-Persona-Manager") or req.query.get("manager", [""])[0]
        if manager != "assistant" or hub.is_read_only(h):
            return False
        try:
            body = req.json()
        except ValueError:
            return False
        if not isinstance(body, dict) or body.get("integrations_v2") is not False:
            return False
        return h.send_json({"error": "Integrations is enabled for this assistant.", "code": "integrations_v2_graduated"}, 409)

    seed()
    d.on_reset(seed)
    d.route("GET", BASE, read)
    d.route("GET", BASE + r"/([^/]+)/([^/]+)", read)
    d.route("GET", CAPABILITIES_BASE, read_capabilities)
    d.route("GET", CAPABILITIES_BASE + r"/([^/]+)/([^/]+)", read_capabilities)
    d.route("PUT", "/api/v1/assistant", graduated)
