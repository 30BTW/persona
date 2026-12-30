#!/usr/bin/env python3
"""The conversation groups mock (scripts/mock/conversation_groups_mock.py, #25987): chats with tags beside the main
conversation, and the group fields as a current hub, one with no group yet and one from before groups answer them.

    python3 scripts/mock/test_conversation_groups_mock.py
"""
import json
import importlib
import os
from pathlib import Path
import sys
import unittest
from unittest.mock import patch

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import mock_domains  # noqa: E402


class FakeHandler:
    def __init__(self, path=""):
        self.path = path
        self.status = None
        self.payload = None

    def send_json(self, payload, status=200):
        self.status = status
        self.payload = payload
        return True


def mount(mode, read_only=False):
    pushed = []
    namespace = {
        "ASSISTANT": [{"session_id": "main", "machine_id": "server"}, {"session_id": "other", "machine_id": "server"}],
        "ASSISTANT_CONFIG": {"main": "main", "machine_id": "server"},
        "STATUS_OF_STATE": {"working": "working", "idle": "idle", "unread": "done", "needs_you": "blocked"},
        "assistant_sess": lambda sid, title, minutes, last: {
            "machine_id": "server",
            "session_id": sid,
            "title": title,
            "last_text": last,
        },
        "assistant_state": lambda space="", archived=False: {"space": space},
        "push_machine": lambda mid: pushed.append(mid),
        "is_read_only": lambda h: read_only,
        "_pushed": pushed,
    }
    registry = mock_domains.Registry(namespace)
    with patch.dict(os.environ, {"MOCK_CONVERSATION_GROUPS": mode}):
        module = importlib.reload(importlib.import_module("conversation_groups_mock"))
        module.register(mock_domains.Domain(registry, "conversation_groups_mock"))
    return namespace, registry


class ConversationGroupsMockTests(unittest.TestCase):
    def test_off_changes_nothing(self):
        hub, _ = mount("")
        self.assertEqual([s["session_id"] for s in hub["ASSISTANT"]], ["main", "other"])
        self.assertEqual(hub["assistant_state"](), {"space": ""})

    def test_groups_and_their_chats(self):
        hub, _ = mount("1")
        self.assertEqual(hub["ASSISTANT"][0]["session_id"], "main")
        answer = hub["assistant_state"]()
        self.assertTrue(answer["conversation_groups_conditional"])
        self.assertTrue(answer["conversation_pins_orthogonal"])
        tags = [g["tag"] for g in answer["conversation_groups"]]
        carried = {t for s in hub["ASSISTANT"] for t in s.get("tags", [])}
        self.assertEqual([t in carried for t in tags], [True, True, False], "the last group is empty")
        self.assertTrue(any("tags" not in s for s in hub["ASSISTANT"][1:]), "a chat without tags has no field")
        self.assertEqual(hub["assistant_state"]("health"), {"space": "health"})

    def test_none_yet_and_an_older_hub(self):
        hub_none, _ = mount("none")
        self.assertEqual(hub_none["assistant_state"]()["conversation_groups"], [])
        hub_old, registry_old = mount("old")
        old = hub_old["assistant_state"]()
        self.assertNotIn("conversation_groups", old)
        self.assertNotIn("conversation_groups_conditional", old)
        self.assertEqual(len(old["conversation_tag_filters"]), 2)
        h = FakeHandler("/api/v1/assistant/conversations/groups-trip/group")
        self.assertTrue(registry_old.http(h, "PUT", "/api/v1/assistant/conversations/groups-trip/group", b"{}"))
        self.assertEqual(h.status, 404)

    def test_group_and_pin_atomic_writes_and_cas_conflict(self):
        hub, registry = mount("1")
        initial_groups = hub["assistant_state"]()["conversation_groups"]

        # Create a new group from a pinned chat: atomically unpins and adds group + tag.
        h = FakeHandler("/api/v1/assistant/conversations/groups-fitness/group")
        body = json.dumps({
            "group": "运动",
            "color": "green",
            "expected_conversation_groups": initial_groups,
        }).encode()
        self.assertTrue(registry.http(h, "PUT", "/api/v1/assistant/conversations/groups-fitness/group", body))
        self.assertEqual(h.status, 200)
        after = hub["assistant_state"]()
        self.assertEqual([g["tag"] for g in after["conversation_groups"]], ["旅行", "装修", "读书会", "运动"])
        self.assertEqual(after["pinned_conversations"], [])
        fitness = next(s for s in hub["ASSISTANT"] if s["session_id"] == "groups-fitness")
        self.assertEqual(fitness["tags"], ["健康", "运动"])

        # Stale expected_conversation_groups returns 409 without mutating.
        h_stale = FakeHandler("/api/v1/assistant/conversations/groups-fitness/group")
        stale_body = json.dumps({"group": "旅行", "expected_conversation_groups": initial_groups}).encode()
        self.assertTrue(registry.http(h_stale, "PUT", "/api/v1/assistant/conversations/groups-fitness/group", stale_body))
        self.assertEqual(h_stale.status, 409)

        # Pinning a grouped chat atomically strips its group tag while keeping loose tags.
        h_pin = FakeHandler("/api/v1/assistant/conversations/groups-fitness/pin")
        self.assertTrue(registry.http(h_pin, "POST", "/api/v1/assistant/conversations/groups-fitness/pin", b""))
        self.assertEqual(h_pin.status, 200)
        self.assertEqual([p["conversation_id"] for p in hub["assistant_state"]()["pinned_conversations"]], ["groups-fitness"])
        self.assertEqual(fitness["tags"], ["健康"])

        # Unpinning removes the pin cleanly.
        h_unpin = FakeHandler("/api/v1/assistant/conversations/groups-fitness/pin")
        self.assertTrue(registry.http(h_unpin, "DELETE", "/api/v1/assistant/conversations/groups-fitness/pin", b""))
        self.assertEqual(h_unpin.status, 200)
        self.assertEqual(hub["assistant_state"]()["pinned_conversations"], [])
        self.assertGreaterEqual(len(hub["_pushed"]), 2)

        # Reset restores initial groups, pins, and conversation tags.
        registry.reset()
        restored = hub["assistant_state"]()
        self.assertEqual([g["tag"] for g in restored["conversation_groups"]], ["旅行", "装修", "读书会"])
        self.assertEqual([p["conversation_id"] for p in restored["pinned_conversations"]], ["groups-fitness"])
        restored_fitness = next(s for s in hub["ASSISTANT"] if s["session_id"] == "groups-fitness")
        self.assertEqual(restored_fitness["tags"], ["健康"])

    def test_read_only_client_and_main_chat_are_rejected(self):
        hub, registry = mount("1", read_only=True)
        h_ro = FakeHandler("/api/v1/assistant/conversations/groups-trip/group")
        self.assertTrue(registry.http(h_ro, "PUT", "/api/v1/assistant/conversations/groups-trip/group", b'{"group":""}'))
        self.assertEqual(h_ro.status, 403)
        h_pin = FakeHandler("/api/v1/assistant/conversations/groups-trip/pin")
        self.assertTrue(registry.http(h_pin, "POST", "/api/v1/assistant/conversations/groups-trip/pin", b""))
        self.assertEqual(h_pin.status, 403)
        self.assertEqual([g["tag"] for g in hub["assistant_state"]()["conversation_groups"]], ["旅行", "装修", "读书会"])

        _, registry_rw = mount("1", read_only=False)
        h_main = FakeHandler("/api/v1/assistant/conversations/main/group")
        main_body = json.dumps({"group": "旅行"}).encode()
        self.assertTrue(registry_rw.http(h_main, "PUT", "/api/v1/assistant/conversations/main/group", main_body))
        self.assertEqual(h_main.status, 400)


if __name__ == "__main__":
    unittest.main()
