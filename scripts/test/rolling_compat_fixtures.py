"""Protocol 2 requests and historical data for the mixed-version suite."""
LEGACY_ROOT = ".jarvis"
LEGACY_START_KEY = "started_by_jarvis"  # Assert that new hubs omit the retired member.
LEGACY_CONTEXT = '<jarvis-context kind="context" title="Fixture">Fixture context</jarvis-context>\n\n'

def paired_env(values):
    out = dict(values)
    for key, value in values.items():
        if key.startswith("PERSONA_"):
            out["JARVIS_" + key.removeprefix("PERSONA_")] = value
    return out


def request_headers(token, op_id=None):
    out = {
        "Authorization": "Bearer " + token,
        "Content-Type": "application/json",
        "X-Persona-Client": "web/compat-fixture",
        "X-Persona-Client-Protocol": "2",
        "X-Persona-Min-Hub-Protocol": "1",
    }
    if op_id:
        out["X-Persona-Op-Id"] = op_id
    return out
