"""The shared shell boundaries used by the trusted Git comparison."""
import json
from pathlib import Path

PATH = "spec/ui-governance/slots.json"
PLATFORMS = {"apple", "android", "harmony", "macos"}


def unique(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError(f"{PATH}: duplicate key {key}")
        result[key] = value
    return result


def declarations(value, prefix=()):
    """Keep the role and source of each declaration, independent of list order."""
    if isinstance(value, dict) and value:
        for key, child in value.items():
            yield from declarations(child, (*prefix, key))
    elif isinstance(value, list) and value:
        for name in value:
            if not isinstance(name, str) or not name:
                raise ValueError(f"{PATH}: invalid slot in {prefix}")
            yield (*prefix, "[]", name)
    elif isinstance(value, str) and value:
        yield (*prefix, value)
    else:
        raise ValueError(f"{PATH}: empty or invalid slot at {prefix}")


class Catalog:
    def __init__(self, text):
        data = json.loads(text, object_pairs_hook=unique)
        if set(data) != PLATFORMS | {"web"}:
            raise ValueError(f"{PATH}: expected Web, Apple, Android, HarmonyOS and macOS slots")
        self.entries = set(declarations(data))
        self.web = data["web"]
        self.builders = {}
        self.placements = {}
        for platform in PLATFORMS:
            for path, roles in data[platform].items():
                if (roles.keys() - {"containers", "builders", "bindings"} or
                        any(not isinstance(group, list) for group in roles.values())):
                    raise ValueError(f"{PATH}: unknown slot role for {path}")
                names = set().union(*roles.values())
                if "headerPlacements" in names:
                    if len(names) != 1 or platform in self.placements:
                        raise ValueError(f"{PATH}: ambiguous placement binding for {platform}")
                    self.placements[platform] = path
                else:
                    self.builders.setdefault(path, set()).update(names)
        self.native_paths = self.builders.keys() | set(self.placements.values())

    def losses(self, candidate):
        return [f"{PATH}: removed managed slot {' / '.join(entry)}"
                for entry in sorted(self.entries - candidate.entries)]


def local():
    return Catalog((Path(__file__).resolve().parents[3] / PATH).read_bytes())
