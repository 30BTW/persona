"""The shared shell boundaries used by the trusted Git comparison."""
import json
from pathlib import Path

PATH = "spec/ui-governance/slots.json"
ROLES = {"containers", "builders", "bindings"}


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


def native_source(path):
    return path.endswith((".swift", ".kt", ".ets")) or path.startswith("harmony/") and path.endswith(".ts")


def rows(data):
    """The legacy client map has no surface or adapter constraint."""
    if not isinstance(data, dict) or not data:
        raise ValueError(f"{PATH}: expected a client map or slots")
    for client, binding in data.items():
        if client != "slots":
            yield client, "", "", binding
            continue
        if not isinstance(binding, list) or not binding:
            raise ValueError(f"{PATH}: expected slot records")
        for row in binding:
            keys = ("client", "surface", "adapter")
            if (not isinstance(row, dict) or set(row) != {*keys, "binding"} or
                    any(not isinstance(row[k], str) or not row[k].strip() for k in keys)):
                raise ValueError(f"{PATH}: expected client, surface, adapter and binding")
            yield row["client"], row["surface"], row["adapter"], row["binding"]


class Catalog:
    def __init__(self, text):
        self.entries = set()
        self.web = None
        self.roles = {}
        self.placements = {}
        self.locations = {}
        data = json.loads(text, object_pairs_hook=unique)
        for client, surface, adapter, binding in rows(data):
            if not client or not isinstance(binding, dict) or not binding:
                raise ValueError(f"{PATH}: invalid binding for {client}")
            prefix = client, surface, adapter
            # Keep the existing Web graph intact, including caller props and array names.
            if client == "web" and "container" in binding:
                if self.web is not None:
                    raise ValueError(f"{PATH}: ambiguous Web header graph")
                self.web = binding
                self.entries.update(declarations(binding, prefix))
                continue
            for path, roles in binding.items():
                if (not isinstance(roles, dict) or not roles or roles.keys() - ROLES or
                        any(not isinstance(group, list) or not group for group in roles.values())):
                    raise ValueError(f"{PATH}: unknown slot role for {path}")
                for role, names in roles.items():
                    for name in names:
                        if not isinstance(name, str) or not name:
                            raise ValueError(f"{PATH}: invalid {role} for {path}")
                        self.entries.add((*prefix, path, role, name))
                        if name == "headerPlacements":
                            if role != "bindings" or self.placements.setdefault(client, path) != path:
                                raise ValueError(f"{PATH}: ambiguous placement binding for {client}")
                            continue
                        self.locations.setdefault((path, name), set()).add((*prefix, role))
                        self.roles.setdefault(path, {}).setdefault(role, set()).add(name)
        if self.roles.keys() & set(self.placements.values()):
            raise ValueError(f"{PATH}: ambiguous placement binding")

    def location(self, path, symbol):
        """Distinguish two suppliers with the same name in different declared roles."""
        return ", ".join("/".join(filter(None, (*prefix, symbol)))
                         for prefix in sorted(self.locations.get((path, symbol), ())))

    def consumers(self, client):
        return {path for (path, _), bindings in self.locations.items()
                if native_source(path) and any(prefix[0] == client for prefix in bindings)}

    @property
    def builders(self):
        """Symbols used for lexical lookup only. Coverage keeps all three roles."""
        return {path: set().union(*roles.values()) for path, roles in self.roles.items()
                if native_source(path)}

    @property
    def native_paths(self):
        return self.builders.keys() | set(self.placements.values())

    def losses(self, candidate):
        legacy = {(client, "", "", *source) for client, _, _, *source in candidate.entries}
        return [f"{PATH}: removed managed slot {' / '.join(filter(None, entry))}"
                for entry in sorted(self.entries - candidate.entries - legacy)]


def local():
    return Catalog((Path(__file__).resolve().parents[3] / PATH).read_bytes())
