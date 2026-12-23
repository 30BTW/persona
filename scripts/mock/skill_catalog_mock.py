"""A chat's skills for its "/" and @ lists (#6171; docs/assistant/assistant.md "Explicit skill mentions",
docs/apple/ios.md "Skills in the / and @ lists"): MOCK_SKILL_CATALOG=1|slow|none|empty.

GET /api/v1/assistant/skills (Persona's conversations and the new conversation page) and
GET /api/v1/sessions/{mid}/{sid}/skills (an Agent's chat) answer the same made-up catalog: five skills (1), the same
after eight seconds (slow: the first read from a computer far away), 409 skill_unavailable (none: a runtime without a
catalog), or an empty catalog (empty). Off, both answer 404, as a hub from before them.
"""
import os
import time

MODE = os.environ.get("MOCK_SKILL_CATALOG", "")
HELP = ("MOCK_SKILL_CATALOG=1|slow|none|empty  a chat's skills in its / and @ lists (#6171): five made-up skills (1), "
        "the same after 8 s (slow), none to offer: 409 skill_unavailable (none), or an empty catalog (empty)",)
SLOW_SECONDS = 8

SKILLS = [
    {"id": "sk-code-review", "name": "code-review", "description": "Check the changes for problems", "source": "user"},
    {"id": "sk-release-notes", "name": "release-notes", "description": "Write release notes from the commits",
     "source": "project · ."},
    {"id": "sk-trip-planner", "name": "trip-planner", "description": "Plan a trip by dates and budget", "source": "user"},
    {"id": "sk-translate-doc", "name": "translate-doc", "description": "Translate a whole document, keeping its layout",
     "source": "user"},
    {"id": "sk-weekly-report", "name": "weekly-report", "description": "Sum up the week's progress", "source": "user"},
]


def catalog(h, req):
    if MODE == "none":
        return h.send_json({"error": "skill selection is unavailable for this runtime", "code": "skill_unavailable"}, 409)
    if MODE == "slow":
        time.sleep(SLOW_SECONDS)
    h.send_json({"catalog_version": 1, "skills": [] if MODE == "empty" else SKILLS, "complete": False})


def register(d):
    d.help(*HELP)
    if not MODE:
        return  # off: both routes answer 404, as a hub from before them
    d.route("GET", "/api/v1/assistant/skills", catalog)
    d.route("GET", r"/api/v1/sessions/(?P<mid>[^/]+)/(?P<sid>[^/]+)/skills", catalog)
