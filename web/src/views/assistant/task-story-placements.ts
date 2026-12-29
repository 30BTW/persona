// Task Story controls use the existing task-detail authority. Each authored control/mount has a stable,
// hidden-by-default entry because the Core UI guard deliberately rejects duplicate one-to-one credits.
import { effectiveUIPlacements } from "../../lib/ui-placements-effective";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

export const TASK_STORY_REGION = "core/tasks.detail-toolbar" satisfies WebUIPlacementRegionID;
export const TASKS_STORY_DIAGRAM = "core/tasks.story-diagram" satisfies WebUIPlacementEntryID;
export const TASK_STORY_CLAIM_LINK = "core/tasks.story-claim-link" satisfies WebUIPlacementEntryID;
export const TASK_STORY_LATEST_CLAIM = "core/tasks.story-latest-claim" satisfies WebUIPlacementEntryID;
export const TASK_STORY_RECORDED_CLAIM = "core/tasks.story-recorded-claim" satisfies WebUIPlacementEntryID;
export const TASK_STORY_REPORTED_CLAIM = "core/tasks.story-reported-claim" satisfies WebUIPlacementEntryID;
export const TASK_STORY_SUMMARY_CHANGE = "core/tasks.story-summary-change" satisfies WebUIPlacementEntryID;
export const TASK_STORY_SCENE_CHANGE = "core/tasks.story-scene-change" satisfies WebUIPlacementEntryID;
export const TASK_STORY_EVENT_EVIDENCE = "core/tasks.story-event-evidence" satisfies WebUIPlacementEntryID;
export const TASK_STORY_HISTORY_EVENTS = "core/tasks.story-history-events" satisfies WebUIPlacementEntryID;
export const TASK_STORY_ORIGIN_EVENT = "core/tasks.story-origin-event" satisfies WebUIPlacementEntryID;
export const TASK_STORY_PRIOR_DECISIONS = "core/tasks.story-prior-decisions" satisfies WebUIPlacementEntryID;
export const TASK_STORY_JOURNEY_BODY = "core/tasks.story-journey-body" satisfies WebUIPlacementEntryID;
export const TASK_STORY_SCENE_JOURNEY = "core/tasks.story-scene-journey" satisfies WebUIPlacementEntryID;
export const TASK_STORY_SHARED_JOURNEY = "core/tasks.story-shared-journey" satisfies WebUIPlacementEntryID;

export const taskStoryPlacementBinding = {
  region: TASK_STORY_REGION,
  entries: {
    "core/tasks.split": { defaultVisibility: "hidden" },
    "core/tasks.merge": { defaultVisibility: "hidden" },
    "core/tasks.parent": { defaultVisibility: "hidden" },
    "core/tasks.subtask": { defaultVisibility: "hidden" },
    "core/tasks.trace": { defaultVisibility: "hidden" },
    "core/tasks.add-gate": { defaultVisibility: "hidden" },
    "core/tasks.add-decision": { defaultVisibility: "hidden" },
    "core/tasks.external-run": { defaultVisibility: "hidden" },
    "core/tasks.done-check": { defaultVisibility: "more" },
    "core/tasks.quiet": { defaultVisibility: "more" },
    "core/tasks.refresh": { defaultVisibility: "more" },
    "core/tasks.delete": { defaultVisibility: "more" },
    "core/tasks.open-deliverables": { defaultVisibility: "pinned" },
    "core/tasks.handoff": { defaultVisibility: "pinned" },
    "core/tasks.watch-info": { defaultVisibility: "pinned" },
    "core/tasks.role-pipeline": { defaultVisibility: "hidden" },
    [TASKS_STORY_DIAGRAM]: { defaultVisibility: "hidden" },
    [TASK_STORY_CLAIM_LINK]: { defaultVisibility: "hidden" },
    [TASK_STORY_LATEST_CLAIM]: { defaultVisibility: "hidden" },
    [TASK_STORY_RECORDED_CLAIM]: { defaultVisibility: "hidden" },
    [TASK_STORY_REPORTED_CLAIM]: { defaultVisibility: "hidden" },
    [TASK_STORY_SUMMARY_CHANGE]: { defaultVisibility: "hidden" },
    [TASK_STORY_SCENE_CHANGE]: { defaultVisibility: "hidden" },
    [TASK_STORY_EVENT_EVIDENCE]: { defaultVisibility: "hidden" },
    [TASK_STORY_HISTORY_EVENTS]: { defaultVisibility: "hidden" },
    [TASK_STORY_ORIGIN_EVENT]: { defaultVisibility: "hidden" },
    [TASK_STORY_PRIOR_DECISIONS]: { defaultVisibility: "hidden" },
    [TASK_STORY_JOURNEY_BODY]: { defaultVisibility: "hidden" },
    [TASK_STORY_SCENE_JOURNEY]: { defaultVisibility: "hidden" },
    [TASK_STORY_SHARED_JOURNEY]: { defaultVisibility: "hidden" },
    "core/tasks.agent-steps": { defaultVisibility: "hidden" },
  },
} as const;

export type TaskStoryPlacementEntryID =
  | typeof TASKS_STORY_DIAGRAM
  | typeof TASK_STORY_CLAIM_LINK
  | typeof TASK_STORY_LATEST_CLAIM
  | typeof TASK_STORY_RECORDED_CLAIM
  | typeof TASK_STORY_REPORTED_CLAIM
  | typeof TASK_STORY_SUMMARY_CHANGE
  | typeof TASK_STORY_SCENE_CHANGE
  | typeof TASK_STORY_EVENT_EVIDENCE
  | typeof TASK_STORY_HISTORY_EVENTS
  | typeof TASK_STORY_ORIGIN_EVENT
  | typeof TASK_STORY_PRIOR_DECISIONS
  | typeof TASK_STORY_JOURNEY_BODY
  | typeof TASK_STORY_SCENE_JOURNEY
  | typeof TASK_STORY_SHARED_JOURNEY;
export const TASK_STORY_PLACEMENT_IDS: readonly TaskStoryPlacementEntryID[] = [
  TASKS_STORY_DIAGRAM,
  TASK_STORY_CLAIM_LINK,
  TASK_STORY_LATEST_CLAIM,
  TASK_STORY_RECORDED_CLAIM,
  TASK_STORY_REPORTED_CLAIM,
  TASK_STORY_SUMMARY_CHANGE,
  TASK_STORY_SCENE_CHANGE,
  TASK_STORY_EVENT_EVIDENCE,
  TASK_STORY_HISTORY_EVENTS,
  TASK_STORY_ORIGIN_EVENT,
  TASK_STORY_PRIOR_DECISIONS,
  TASK_STORY_JOURNEY_BODY,
  TASK_STORY_SCENE_JOURNEY,
  TASK_STORY_SHARED_JOURNEY,
];
const KNOWN_IDS = new Set<string>(TASK_STORY_PLACEMENT_IDS);

/** Positive fields are intentionally explicit: the UI guard proves each one against the same entry constant. */
export function projectTaskStory(placements: PublicPlacements | undefined, formFactor: UIPlacementFormFactor) {
  const bucket = effectiveUIPlacements(placements, webUIPlacementScope(formFactor))
    .find((item) => item.region_id === TASK_STORY_REGION);
  const visibility = new Map<TaskStoryPlacementEntryID, UIPlacementVisibility>(
    TASK_STORY_PLACEMENT_IDS.map((id) => [id, "hidden"]),
  );
  for (const entry of bucket?.entries ?? []) {
    if (!entry.binding?.hosts.includes("web") || !entry.visibility || !KNOWN_IDS.has(entry.id)) continue;
    visibility.set(entry.id as TaskStoryPlacementEntryID, entry.visibility);
  }
  return {
    showClaimLink: visibility.get(TASK_STORY_CLAIM_LINK) !== "hidden",
    showLatestClaim: visibility.get(TASK_STORY_LATEST_CLAIM) !== "hidden",
    showRecordedClaim: visibility.get(TASK_STORY_RECORDED_CLAIM) !== "hidden",
    showReportedClaim: visibility.get(TASK_STORY_REPORTED_CLAIM) !== "hidden",
    showSummaryChange: visibility.get(TASK_STORY_SUMMARY_CHANGE) !== "hidden",
    showSceneChange: visibility.get(TASK_STORY_SCENE_CHANGE) !== "hidden",
    showEventEvidence: visibility.get(TASK_STORY_EVENT_EVIDENCE) !== "hidden",
    showHistoryEvents: visibility.get(TASK_STORY_HISTORY_EVENTS) !== "hidden",
    showOriginEvent: visibility.get(TASK_STORY_ORIGIN_EVENT) !== "hidden",
    showPriorDecisions: visibility.get(TASK_STORY_PRIOR_DECISIONS) !== "hidden",
    showJourneyBody: visibility.get(TASK_STORY_JOURNEY_BODY) !== "hidden",
    showSceneJourney: visibility.get(TASK_STORY_SCENE_JOURNEY) !== "hidden",
    showSharedJourney: visibility.get(TASK_STORY_SHARED_JOURNEY) !== "hidden",
  };
}
