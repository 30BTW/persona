"""An extension's side panel page (placement side_panel, #29519), a domain of scripts/mock/mock_domains.py.

MOCK_EXTENSION_SIDE_PANEL=1 (with MOCK_EXTENSIONS=1): a made-up reader extension, "Example Reader", with a Library
page in the sidebar (nav_page) and a Reading page (side_panel) the web opens beside any page. The Reading page turns
the pages of a short made-up text with Next and Previous, the page it is on kept in its state, so a check can move to
another page of the app and see the panel still at the page it turned to. All text is invented.
"""
import json
import os

HELP = ("MOCK_EXTENSION_SIDE_PANEL=1  (with MOCK_EXTENSIONS=1) A made-up reader extension (#29519): a Library "
        "nav_page and a Reading side_panel page the web opens beside any page; Next and Previous turn its pages, "
        "the page kept in its state")
MODE = os.environ.get("MOCK_EXTENSION_SIDE_PANEL") == "1"
EXT = "example-reader"
NAME = "Example Reader"

# A made-up text, one paragraph per page.
PAGES = [
    "The lighthouse keeper woke before the gulls. She climbed the ninety steps with a lantern, counting them as her "
    "mother had, and stopped at the forty-fourth where the wall was warm from the sun of the day before.",
    "Below, the harbour was still asleep. Two boats leaned against each other like tired horses, and a rope slapped "
    "against a mast in no hurry at all.",
    "At the top she wiped the great lens with a cloth kept only for that, and the light, which had turned all night "
    "for nobody, turned once more for her.",
    "Then she sat on the iron floor with her tea and wrote in the log: calm sea, wind from the west, one ship far "
    "out, going somewhere else.",
]


def _page(n):
    n = max(0, min(n, len(PAGES) - 1))
    return n, PAGES[n]


def _state(raw):
    try:
        return int(json.loads(raw or "{}").get("page", 0))
    except (ValueError, TypeError, AttributeError):
        return 0


def _reading(n):
    n, text = _page(n)
    nav = []
    if n > 0:
        nav.append({"type": "button", "title": "Previous", "action": {"id": "prev"}})
    if n < len(PAGES) - 1:
        nav.append({"type": "button", "title": "Next", "action": {"id": "next"}})
    return {
        "title": "The Lighthouse",
        "state": json.dumps({"page": n}),
        "sections": [
            {"key": "text", "items": [
                {"type": "text", "text": f"Chapter 1 · page {n + 1} of {len(PAGES)}", "style": "caption"},
                {"type": "markdown", "text": text},
                {"type": "progress", "label": "Read", "ratio": (n + 1) / len(PAGES)},
            ]},
            {"key": "nav", "items": nav},
        ],
    }


def _library():
    return {"title": "Library", "sections": [{"title": "Reading now", "items": [
        {"type": "row", "key": "lighthouse", "title": "The Lighthouse", "subtitle": "A made-up story · page 1 of 4",
         "icon": "doc"},
        {"type": "text", "text": "Open the reader beside any page with the side panel button above."},
    ]}]}


def reading(handler, req):
    body = json.loads(req.body) if req.body else {}
    n = _state(body.get("state"))
    action = body.get("action")
    if action == "next":
        n += 1
    elif action == "prev":
        n -= 1
    handler.send_json({"view": _reading(n)})
    return True


def library(handler, _req):
    handler.send_json({"view": _library()})
    return True


def register(d):
    d.help(HELP)
    if not (MODE and d.hub.PLUGINS_MODE):
        return  # off: the catalog lists no reader; the help line stays
    d.hub.EXTENSION_UI_EXTRA.extend([
        {"plugin": EXT, "plugin_name": NAME, "id": "library", "title": "Library", "placement": "nav_page", "size": "full",
         "icon": "doc"},
        {"plugin": EXT, "plugin_name": NAME, "id": "reading", "title": "Reading", "placement": "side_panel", "size": "full"},
    ])
    d.route(["GET", "POST"], f"/api/v1/extensions/{EXT}/-/ui/reading", reading)
    d.route(["GET", "POST"], f"/api/v1/extensions/{EXT}/-/ui/library", library)
