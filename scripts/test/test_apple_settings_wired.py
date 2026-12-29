#!/usr/bin/env python3
"""Every placement row shown in Apple Interface Layout settings must have a display read.

The registry declares ids; governance requires that a settings-listed entry is actually consumed
by production UI code. This guard parses the settings pages and placement enums and fails when an
entry has no reference outside the settings/declaration files.
"""
from __future__ import annotations

import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
SETTINGS = ROOT / "apple/Persona/Views/Settings/SecondaryLayoutSettings.swift"
PAGE = ROOT / "apple/Persona/Views/Settings/ConversationLayoutSettingsPage.swift"
MODULE = ROOT / "apple/Packages/PersonaModuleAPI/Sources/PersonaModuleAPI/SecondaryPagePlacements.swift"
PROD = ROOT / "apple/Persona"

# Rows explicitly filtered out of the settings page (retired direction action, #44883).
SETTINGS_FILTERED = {
    ("agentRow", "moveDirection"),
}

# Direct settings rows that are not SecondaryPlacementRegion pages.
DIRECT_ROWS = {
    "core/model.agy-manage-accounts": ("apple/Persona/Views/NewChat/AgyAccountPicker.swift", "AgyManageAccounts"),
}

# A placement id can have several host surfaces. Every surface that is not explicitly an
# intentional separate mount must read the same placement case. Each tuple is
# (file path substring, enum token, case token).
REQUIRED_CASE_READS = {
    "core/tasks.create": [
        ("apple/Persona/Features/TasksKernel/TasksKernelPlaceView.swift", "TaskBoardPlacement", ".create"),
        ("apple/Persona/Features/TasksKernel/CoreTasksListView.swift", "TaskBoardPlacement", ".create"),
    ],
    "core/tasks.add-gate": [
        ("apple/Persona/Features/TasksKernel/CoreTaskDetailView.swift", "TaskDetailPlacement", ".addGate"),
    ],
    "core/tasks.list-complete": [
        ("apple/Persona/Features/TasksKernel/CoreTasksListView.swift", "TaskListPlacement", ".complete"),
    ],
    "core/tasks.list-delete": [
        ("apple/Persona/Features/TasksKernel/CoreTasksListView.swift", "TaskListPlacement", ".delete"),
    ],
    "core/tasks.list-open": [
        ("apple/Persona/Features/TasksKernel/CoreTasksListView.swift", "TaskListPlacement", ".open"),
    ],
    "core/tasks.mark-seen": [
        ("apple/Persona/Features/TasksKernel/CoreTaskDetailView.swift", "TaskDetailPlacement", ".markSeen"),
    ],
    "core/tasks.edit": [
        ("apple/Persona/Features/TasksKernel/CoreTaskDetailView.swift", "TaskDetailPlacement", ".edit"),
    ],
    "core/tasks.rename": [
        ("apple/Persona/Features/TasksKernel/CoreTaskDetailView.swift", "TaskDetailPlacement", ".rename"),
    ],
    "core/tasks.link-agent": [
        ("apple/Persona/Features/TasksKernel/CoreTaskDetailView.swift", "TaskDetailPlacement", ".linkAgent"),
    ],
}

# Surfaces deliberately not bound to the registered placement (reported in the PR body).
INTENTIONAL_UNBOUND_SURFACES = {
    "CoreTaskBlockers.swift": "web keeps the prerequisite section's own Add entry when add-gate is hidden",
    "TaskWorkspaceBoardView.swift": "empty-board New Task guide stays visible, like web empty-state guidance",
    "AssistantTopBar.swift": "top-bar conversation menu is a separate mount from the sidebar row menu",
    "ChatWorkspaceSplit.swift": "the invisible Cmd+F keyboard shortcut is not a visible header entry",
}


def read(path: Path) -> str:
    return path.read_text(encoding="utf-8")


def region_to_enum(settings_text: str) -> dict[str, str]:
    """Map `case .region: EnumType.allCases...` rows declarations."""
    mapping: dict[str, str] = {}
    for match in re.finditer(r"case\s+\.(\w+)\s*:\s*(\w+)\.allCases", settings_text):
        mapping[match.group(1)] = match.group(2)
    return mapping


def page_regions(settings_text: str) -> set[str]:
    """Regions reachable from SecondaryLayoutPage.regions plus direct region links in the page."""
    block = re.search(r"var regions:\s*\[SecondaryPlacementRegion\][^}]*\}(?=\n\})", settings_text, re.S)
    text = block.group(0) if block else settings_text
    regions = set(re.findall(r"\.(\w+)\b", text))
    page_text = read(PAGE)
    for link in re.findall(r"SecondaryLayoutRegionView\(region:\s*\.(\w+)\)", page_text):
        regions.add(link)
    return regions


def enum_cases(module_text: str, enum_name: str) -> list[tuple[str, str]]:
    match = re.search(rf"public enum {enum_name}\b[^{{]*\{{(.*?)\n\}}", module_text, re.S)
    if not match:
        return []
    body = match.group(1)
    return [(name, raw) for name, raw in re.findall(r"case\s+(\w+)\s*=\s*\"([^\"]+)\"", body)]


def production_corpus() -> str:
    chunks = []
    for path in PROD.rglob("*.swift"):
        if "/Views/Settings/" in str(path):
            continue
        chunks.append(read(path))
    return "\n".join(chunks)


def production_files() -> list[Path]:
    return [p for p in PROD.rglob("*.swift") if "/Views/Settings/" not in str(p)]


def check_entry_points() -> list[str]:
    """Check the explicit multi-surface inventory for ids with more than one host entry.

    A generic "same localized title means the same action" scan is not possible: shared strings are
    reused by confirmations, personal todos, board cards and unrelated rows, so the inventory below
    is maintained per placement id instead.
    """
    failures: list[str] = []
    files = production_files()

    for basename in INTENTIONAL_UNBOUND_SURFACES:
        if not any(p.name == basename for p in files):
            failures.append(
                f"intentional unbound surface {basename} no longer exists; update the inventory"
            )

    for entry_id, required in REQUIRED_CASE_READS.items():
        for path_part, enum_token, case_token in required:
            matches = [p for p in files if path_part in str(p)]
            if not matches:
                failures.append(f"{entry_id}: required surface missing {path_part}")
                continue
            text = read(matches[0])
            if enum_token not in text or case_token not in text:
                failures.append(
                    f"{entry_id}: {path_part} must read {enum_token}{case_token} "
                    "so every visible entry is gated"
                )
    return failures


def row_regions(settings_text: str) -> dict[str, bool]:
    """Region case -> whether its `rows` expression is non-empty."""
    out: dict[str, bool] = {}
    for m in re.finditer(r"case\s+\.(\w+)\s*:\s*(\[[^\n]*\]|\w+\.allCases[^\n]*)", settings_text):
        region, expr = m.group(1), m.group(2)
        out[region] = expr.strip() != "[]"
    return out

def check_quick_actions_and_window_width() -> list[str]:
    """Second-entry guards for the iPhone quick bar and window-width settings filtering."""
    failures: list[str] = []
    detail = ROOT / "apple/Persona/Features/TasksKernel/CoreTaskDetailView.swift"
    text = read(detail)
    start = text.find("private func quickActionsBar")
    helper_start = text.find("private func editQuickAction", start)
    end = helper_start if helper_start != -1 else text.find("private func actionLabel", start)
    bar = text[start:end]
    if "editButton(detail)" in bar:
        failures.append("quickActionsBar still draws editButton unconditionally in a layout arrangement")
    if bar.count("editQuickAction(detail)") != 3:
        failures.append("quickActionsBar must gate Edit in all three arrangements via editQuickAction")
    helper = text[text.find("private func editQuickAction"):text.find("private func actionLabel")]
    if "if layout.isVisible(.edit)" not in helper or "editButton(detail)" not in helper:
        failures.append("editQuickAction must wrap editButton in layout.isVisible(.edit)")

    secondary = read(ROOT / "apple/Persona/Views/Settings/SecondaryLayoutSettings.swift")
    if "ApplePlacementWindowGate.shows(" not in secondary:
        failures.append("SecondaryLayoutSettings must filter regular-only rows by window width gate")
    if "scope != .iPhone || !Self.regularOnlyRowIDs" in secondary:
        failures.append("SecondaryLayoutSettings must not filter rows by device idiom/scope")

    header_page = read(ROOT / "apple/Persona/Views/Settings/ConversationLayoutSettingsPage.swift")
    if "ApplePlacementWindowGate.shows(" not in header_page or "regularWidthOnlyIDs" not in header_page:
        failures.append("Conversation Layout header rows must be window-width gated for Duo")
    return failures


def check_archive_swipe_uses_same_placement() -> list[str]:
    """Archive's swipe action, long-press menu and drawer gesture mark share one gate."""
    path = ROOT / "apple/Persona/Views/Assistant/AssistantSidebar.swift"
    text = read(path)
    failures: list[str] = []
    row_match = re.search(r"^    (?:private )?func row\(_ s: Session\b", text, re.M)
    if not row_match:
        return ["sidebar conversation row function was not found; archive guard cannot inspect the implementation"]

    next_func = re.search(r"^    (?:private )?func \w+", text[row_match.end():], re.M)
    if not next_func:
        return ["next sidebar function boundary was not found; archive guard refuses to scan the whole file"]

    row = text[row_match.start():row_match.end() + next_func.start()]

    if "let menuLayout = ConversationMenuLayout(model.hub)" not in row:
        failures.append("sidebar archive menu must read ConversationMenuLayout")
    if "let archiveVisible = menuLayout.shows(.archive)" not in row:
        failures.append("sidebar archive swipe must derive archiveVisible from ConversationMenuLayout.archive")
    if "else if archiveVisible {" not in row or "archive.tint(Theme.accent)" not in row:
        failures.append("sidebar swipe Actions must use archiveVisible")
    if "if archiveVisible {" not in row:
        failures.append("sidebar long-press Archive must use the same archiveVisible gate")
    if "hasTrailingSwipe = historySection == .pinned ? target != nil : archiveVisible" not in row:
        failures.append("SwipeRowMark must follow the same archive swipe condition")
    if ".background { if !kept && hasTrailingSwipe { SwipeRowMark() } }" not in row:
        failures.append("SwipeRowMark must be attached only when a trailing swipe action exists")
    return failures


def check_start_failure_remove_gate() -> list[str]:
    """The failed-start sheet's Remove button is the same panelRemoveTask entry as the header menu."""
    failures: list[str] = []
    path = ROOT / "apple/Persona/Views/Assistant/Tasks/TaskSheets.swift"
    text = read(path)
    match = re.search(r"case \.startFailure\b[^\n]*\n(.*?)(?=\n\s*case \.)", text, re.S)
    if not match:
        return ["TaskSheets startFailure branch not found; the remove gate cannot be inspected"]
    branch = match.group(1)
    gate = "SecondaryLayout<HeaderOverflowPlacement>(AppModel.shared.hub).isVisible(.panelRemoveTask)"
    if gate not in branch:
        failures.append("startFailure branch must gate Remove with " + gate)

    call_start = branch.find("TaskRetryButtons(")
    if call_start == -1:
        failures.append("startFailure branch must pass remove to TaskRetryButtons")
        return failures
    depth = 0
    call_end = -1
    for index in range(call_start + len("TaskRetryButtons"), len(branch)):
        char = branch[index]
        if char == "(":
            depth += 1
        elif char == ")":
            depth -= 1
            if depth == 0:
                call_end = index
                break
    call = branch[call_start:call_end if call_end != -1 else len(branch)]
    remove_match = re.search(r"remove:\s*(.*?)(?:\n\s*\)|\Z)", call, re.S)
    if not remove_match:
        failures.append("startFailure branch must pass remove to TaskRetryButtons")
    else:
        expression = remove_match.group(1)
        if ".panelRemoveTask" not in expression:
            failures.append("startFailure remove must read .panelRemoveTask visibility")
        if "nil" not in expression:
            failures.append("startFailure Remove must pass nil when panelRemoveTask is hidden")
        if "?" not in expression:
            failures.append("startFailure remove must be conditional on panelRemoveTask visibility")
    return failures


def main() -> int:
    settings_text = read(SETTINGS)
    module_text = read(MODULE)
    enum_by_region = region_to_enum(settings_text)
    regions = page_regions(settings_text)
    corpus = production_corpus()

    missing: list[str] = []
    checked = 0

    for region in sorted(regions):
        enum_name = enum_by_region.get(region)
        if not enum_name:
            continue
        for case_name, entry_id in enum_cases(module_text, enum_name):
            if (region, case_name) in SETTINGS_FILTERED:
                continue
            checked += 1
            token = f".{case_name}"
            if token in corpus or entry_id in corpus:
                continue
            missing.append(f"{region}/{enum_name}.{case_name} ({entry_id})")

    for entry_id, (reader, token) in DIRECT_ROWS.items():
        checked += 1
        reader_path = ROOT / reader
        text = read(reader_path) if reader_path.exists() else ""
        if entry_id not in text and token not in text:
            missing.append(f"direct {entry_id} not read in {reader}")

    if missing:
        print("Apple settings rows without a display read:")
        for item in missing:
            print(f"  - {item}")
        return 1

    reachable = page_regions(settings_text)
    for region, has_rows in row_regions(settings_text).items():
        if has_rows and region not in reachable:
            missing.append(f"region {region} has settings rows but no settings page entry")
    if missing:
        print("Apple settings reachability failures:")
        for item in missing:
            print(f"  - {item}")
        return 1

    quick_action_failures = check_quick_actions_and_window_width()
    if quick_action_failures:
        print("Apple quick-action/window-width failures:")
        for item in quick_action_failures:
            print(f"  - {item}")
        return 1

    archive_swipe_failures = check_archive_swipe_uses_same_placement()
    if archive_swipe_failures:
        print("Apple archive swipe placement failures:")
        for item in archive_swipe_failures:
            print(f"  - {item}")
        return 1

    entry_point_failures = check_entry_points()
    if entry_point_failures:
        print("Apple settings second-entry failures:")
        for item in entry_point_failures:
            print(f"  - {item}")
        return 1

    start_failure_failures = check_start_failure_remove_gate()
    if start_failure_failures:
        print("Apple start-failure remove placement failures:")
        for item in start_failure_failures:
            print(f"  - {item}")
        return 1

    print(f"Apple settings wiring: {checked} listed entries each have a production read; all row regions reachable; every listed entry point reads its placement")
    return 0


if __name__ == "__main__":
    sys.exit(main())
