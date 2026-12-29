// Web task detail uses the same ordered projection for Core and contributed header actions.
import { effectiveUIPlacements, orderPlacementGroup } from "../../lib/ui-placements-effective";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";
import {
  TASK_STORY_PLACEMENT_IDS,
  type TaskStoryPlacementEntryID,
} from "../assistant/task-story-placements";

export const TASKS_DETAIL_TOOLBAR_REGION = "core/tasks.detail-toolbar" satisfies WebUIPlacementRegionID;

export const TASKS_DONE_CHECK = "core/tasks.done-check" satisfies WebUIPlacementEntryID;
export const TASKS_QUIET = "core/tasks.quiet" satisfies WebUIPlacementEntryID;
export const TASKS_REFRESH = "core/tasks.refresh" satisfies WebUIPlacementEntryID;
export const TASKS_DELETE = "core/tasks.delete" satisfies WebUIPlacementEntryID;
export const TASKS_OPEN_DELIVERABLES = "core/tasks.open-deliverables" satisfies WebUIPlacementEntryID;
export const TASKS_HANDOFF = "core/tasks.handoff" satisfies WebUIPlacementEntryID;
export const TASKS_WATCH_INFO = "core/tasks.watch-info" satisfies WebUIPlacementEntryID;
export const TASKS_ROLE_PIPELINE = "core/tasks.role-pipeline" satisfies WebUIPlacementEntryID;
export const TASKS_STORY_DIAGRAM = "core/tasks.story-diagram" satisfies WebUIPlacementEntryID;
export const TASKS_AGENT_STEPS = "core/tasks.agent-steps" satisfies WebUIPlacementEntryID;

export const RELEASED_TASK_DETAIL_TOOL_IDS = [
  "core/tasks.split", "core/tasks.merge", "core/tasks.parent", "core/tasks.subtask", "core/tasks.trace",
] as const satisfies readonly WebUIPlacementEntryID[];

const RELEASED_MENU_IDS = [
  ...RELEASED_TASK_DETAIL_TOOL_IDS, "core/tasks.add-gate", "core/tasks.add-decision", "core/tasks.external-run",
] as const satisfies readonly WebUIPlacementEntryID[];

export const tasksDetailToolbarPlacementBinding = {
  region: TASKS_DETAIL_TOOLBAR_REGION,
  entries: {
    "core/tasks.split": { defaultVisibility: "hidden" },
    "core/tasks.merge": { defaultVisibility: "hidden" },
    "core/tasks.parent": { defaultVisibility: "hidden" },
    "core/tasks.subtask": { defaultVisibility: "hidden" },
    "core/tasks.trace": { defaultVisibility: "hidden" },
    "core/tasks.add-gate": { defaultVisibility: "hidden" },
    "core/tasks.add-decision": { defaultVisibility: "hidden" },
    "core/tasks.external-run": { defaultVisibility: "hidden" },
    [TASKS_DONE_CHECK]: { defaultVisibility: "more" as UIPlacementVisibility },
    [TASKS_QUIET]: { defaultVisibility: "more" as UIPlacementVisibility },
    [TASKS_REFRESH]: { defaultVisibility: "more" as UIPlacementVisibility },
    [TASKS_DELETE]: { defaultVisibility: "more" as UIPlacementVisibility },
    [TASKS_OPEN_DELIVERABLES]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [TASKS_HANDOFF]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [TASKS_WATCH_INFO]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [TASKS_ROLE_PIPELINE]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [TASKS_STORY_DIAGRAM]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    "core/tasks.story-claim-link": { defaultVisibility: "hidden" },
    "core/tasks.story-latest-claim": { defaultVisibility: "hidden" },
    "core/tasks.story-recorded-claim": { defaultVisibility: "hidden" },
    "core/tasks.story-reported-claim": { defaultVisibility: "hidden" },
    "core/tasks.story-summary-change": { defaultVisibility: "hidden" },
    "core/tasks.story-scene-change": { defaultVisibility: "hidden" },
    "core/tasks.story-event-evidence": { defaultVisibility: "hidden" },
    "core/tasks.story-history-events": { defaultVisibility: "hidden" },
    "core/tasks.story-origin-event": { defaultVisibility: "hidden" },
    "core/tasks.story-prior-decisions": { defaultVisibility: "hidden" },
    "core/tasks.story-journey-body": { defaultVisibility: "hidden" },
    "core/tasks.story-scene-journey": { defaultVisibility: "hidden" },
    "core/tasks.story-shared-journey": { defaultVisibility: "hidden" },
    [TASKS_AGENT_STEPS]: { defaultVisibility: "hidden" as UIPlacementVisibility },
  },
} as const;

export type TasksDetailToolbarEntryID = keyof typeof tasksDetailToolbarPlacementBinding.entries;
export type TasksDetailHeaderActionID = Exclude<TasksDetailToolbarEntryID,
  typeof TASKS_OPEN_DELIVERABLES | typeof TASKS_WATCH_INFO | typeof TASKS_STORY_DIAGRAM | typeof TASKS_AGENT_STEPS | TaskStoryPlacementEntryID>;

export const TASKS_DETAIL_TOOLBAR_ENTRY_IDS = Object.keys(tasksDetailToolbarPlacementBinding.entries) as TasksDetailToolbarEntryID[];
const KNOWN_IDS = new Set<string>(TASKS_DETAIL_TOOLBAR_ENTRY_IDS);
// The Steps section has a place of its own: left in the order, it would shift the actions around it even while hidden.
const ORDERED_IDS = TASKS_DETAIL_TOOLBAR_ENTRY_IDS.filter((id) => id !== TASKS_AGENT_STEPS);
const STORY_IDS = new Set<string>(TASK_STORY_PLACEMENT_IDS);

export interface ProjectedTasksDetailToolbar {
  /** Header actions rendered directly in the sticky detail bar, in projected order. */
  pinnedHeader: readonly TasksDetailHeaderActionID[];
  /** Header actions tucked inside the ⋯ overflow menu, in projected order. */
  moreHeader: readonly TasksDetailHeaderActionID[];
  /** Effective visibility for every registered entry in `core/tasks.detail-toolbar`. */
  visibility: Readonly<Record<TasksDetailToolbarEntryID, UIPlacementVisibility>>;
  /** Whether task deliverables sections (`TaskDeliverables`) are visible. */
  showDeliverables: boolean;
  /** Whether command watch controls (`TaskWatchInfo`) are visible. */
  showWatchInfo: boolean;
  /** Whether the optional Task Story evidence-filtering diagram is visible. */
  showStoryDiagram: boolean;
  /** Whether the optional Steps section (the lead Agent's checklist, #49376) is visible. */
  showAgentSteps: boolean;
  limit?: number;
}

// Keep shipped menu rows where they were until the user accepts a placement.
// New IDs outside this set always use their declared default.
const BUNDLED_VISIBILITY = Object.fromEntries(
  Object.entries(tasksDetailToolbarPlacementBinding.entries).map(([id, entry]) => [id, entry.defaultVisibility]),
) as Record<TasksDetailToolbarEntryID, UIPlacementVisibility>;
for (const id of RELEASED_MENU_IDS) BUNDLED_VISIBILITY[id] = "more";

export function projectTasksDetailToolbar(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedTasksDetailToolbar {
  const bucket = effectiveUIPlacements(placements, webUIPlacementScope(formFactor))
    .find(item => item.region_id === TASKS_DETAIL_TOOLBAR_REGION);
  const visibility = new Map<TasksDetailToolbarEntryID, UIPlacementVisibility>(
    Object.entries(BUNDLED_VISIBILITY) as [TasksDetailToolbarEntryID, UIPlacementVisibility][],
  );
  const adopted = new Set<TasksDetailToolbarEntryID>();
  for (const entry of bucket?.entries ?? []) {
    if (!entry.binding?.hosts.includes("web") || !entry.visibility || !KNOWN_IDS.has(entry.id)) continue;
    const id = entry.id as TasksDetailToolbarEntryID;
    adopted.add(id);
    visibility.set(id, entry.visibility);
  }

  const order = orderPlacementGroup(ORDERED_IDS, adopted);
  const cap = bucket?.limit !== undefined && bucket.limit >= 0 ? bucket.limit : undefined;
  const pinnedHeader: TasksDetailHeaderActionID[] = [];
  const spilledHeader: TasksDetailHeaderActionID[] = [];
  const explicitMoreHeader: TasksDetailHeaderActionID[] = [];

  for (const id of order) {
    if (id === TASKS_OPEN_DELIVERABLES || id === TASKS_WATCH_INFO || id === TASKS_STORY_DIAGRAM || STORY_IDS.has(id)) continue;
    const actionId = id as TasksDetailHeaderActionID;
    const vis = visibility.get(id);
    if (vis === "pinned") {
      if (cap === undefined || pinnedHeader.length < cap) {
        pinnedHeader.push(actionId);
      } else {
        visibility.set(id, "more");
        spilledHeader.push(actionId);
      }
    } else if (vis === "more") {
      explicitMoreHeader.push(actionId);
    }
  }

  return {
    pinnedHeader,
    moreHeader: [...spilledHeader, ...explicitMoreHeader],
    visibility: Object.fromEntries(visibility) as Record<TasksDetailToolbarEntryID, UIPlacementVisibility>,
    showDeliverables: visibility.get(TASKS_OPEN_DELIVERABLES) !== "hidden",
    showWatchInfo: visibility.get(TASKS_WATCH_INFO) !== "hidden",
    showStoryDiagram: visibility.get(TASKS_STORY_DIAGRAM) !== "hidden",
    showAgentSteps: visibility.get(TASKS_AGENT_STEPS) !== "hidden",
    limit: bucket?.limit,
  };
}
