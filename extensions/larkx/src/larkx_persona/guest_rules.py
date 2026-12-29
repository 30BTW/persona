"""Early filtering only. The manager resolves its own policy before handing over a turn."""

MODES = ("off", "shadow", "all_confirm", "auto")
SCOPES = ("inherit", "off", "allowlist", "all_except")


def _identifier(value):
    return isinstance(value, str) and 0 < len(value) <= 128 and value == value.strip()


def _ids(values):
    return (isinstance(values, list) and len(values) <= 32 and all(map(_identifier, values))
            and len(set(values)) == len(values))


def _index(rows, key, lists):
    if not isinstance(rows, list) or len(rows) > 32:
        return None
    fields = {key, "mode", "topic_allow", "topic_deny", *lists}
    if key == "sender_id":
        fields.update(("dm_plain", "group_scope"))
    result = {}
    for row in rows:
        if not isinstance(row, dict) or not fields.issuperset(row):
            return None
        row = row.copy()
        if row.get("dm_plain") == "inherit":
            del row["dm_plain"]
        elif row.get("dm_plain") in ("true", "false"):
            row["dm_plain"] = row["dm_plain"] == "true"
        for field in lists:
            value = row.get(field)
            if isinstance(value, str):
                row[field] = [item.strip() for item in value.split(",")] if value.strip() else []
        if (not _identifier(row.get(key)) or row[key] in result
                or row.get("mode", "inherit") not in (*MODES, "inherit")
                or row.get("group_scope", "inherit") not in SCOPES
                or not isinstance(row.get("dm_plain", False), bool)
                or any(not _ids(row.get(field, [])) for field in lists)
                or any(not isinstance(row.get(field, ""), str) or len(row.get(field, "")) > 2000
                       for field in ("topic_allow", "topic_deny"))):
            return None
        result[row[key]] = row
    return result


class GuestRules:
    def __init__(self, settings):
        people = _index(settings.get("guest_sender_rules", []), "sender_id", ("groups", "excluded_groups"))
        rooms = _index(settings.get("guest_group_rules", []), "chat_id", ("allowed_senders",))
        self.active = people != {} or rooms != {}
        self.people = people or {}
        self.rooms = rooms or {}
        self.mode = settings.get("guest_dm_mode", "off")
        self.invalid = (people is None or rooms is None or
                        (self.active and (settings.get("guest_group_scope", "allowlist") not in SCOPES[1:]
                                          or not _ids(settings.get("guest_groups", []))
                                          or not _ids(settings.get("guest_excluded_groups", []))
                                          or not _ids(settings.get("guest_dm_allowed_chats", [])))))

    def mode_for(self, sender, chat, group):
        if self.invalid or self.mode not in MODES or self.mode == "off":
            return "off"
        mode = self.people.get(sender, {}).get("mode", "inherit")
        if mode == "inherit":
            mode = self.mode
        room = self.rooms.get(chat, {}) if group else {}
        members = room.get("allowed_senders")
        if members and sender not in members:
            return "off"
        limit = room.get("mode", "inherit")
        return mode if limit == "inherit" else min(mode, limit, key=MODES.index)

    def effective_mode_for(self, sender, chat, group, perspective=None):
        """Resolve the guest reply mode with opt-in Perspective tightening (never weaker than mode_for)."""
        base = self.mode_for(sender, chat, group)
        if perspective is None or not getattr(perspective, "enabled", False):
            return base
        from .perspective import effective_guest_mode
        return effective_guest_mode(base, perspective)

    def allows_group(self, sender, chat, scope, groups, excluded):
        person = self.people.get(sender, {})
        if scope == "off" or (self.active and chat in excluded) or chat in person.get("excluded_groups", ()):
            return False
        if person.get("group_scope", "inherit") != "inherit":
            scope, groups = person["group_scope"], person.get("groups", ())
        return ((scope == "allowlist" and chat in groups)
                or (scope == "all_except" and chat not in excluded))
