// Pure runtime projection for `core/message.process-blocks` (#28869 Phase 8-2).
// Projects vertical top-to-bottom rendering order across the 5 turn blocks and visibility for the
// 4 non-protected blocks. `core/message.answer-body` is HOST-PROTECTED / NON-HIDEABLE (reorderable only).
import type { ShellContribution } from "../../core/ui-contracts";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { projectUIPlacements, webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

type ProcessBlock = Extract<ShellContribution, { role: "message-stream"; region: "core/message.process-blocks" }>;

export const MESSAGE_PROCESS_BLOCKS_REGION = "core/message.process-blocks" satisfies ProcessBlock["region"];

export const MESSAGE_THINKING_BLOCK = "core/message.thinking-block" satisfies ProcessBlock["id"];
export const MESSAGE_WORK_STEPS = "core/message.work-steps" satisfies ProcessBlock["id"];
export const MESSAGE_ANSWER_BODY = "core/message.answer-body" satisfies ProcessBlock["id"];
export const MESSAGE_TURN_SOURCES = "core/message.turn-sources" satisfies ProcessBlock["id"];
export const MESSAGE_TURN_CHANGES = "core/message.turn-changes" satisfies ProcessBlock["id"];

export const messageProcessBlocksPlacementBinding = {
  region: MESSAGE_PROCESS_BLOCKS_REGION,
  entries: {
    [MESSAGE_THINKING_BLOCK]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [MESSAGE_WORK_STEPS]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [MESSAGE_ANSWER_BODY]: { defaultVisibility: "pinned" as UIPlacementVisibility, nonHideable: true },
    [MESSAGE_TURN_SOURCES]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [MESSAGE_TURN_CHANGES]: { defaultVisibility: "pinned" as UIPlacementVisibility },
  },
} as const;

export type MessageProcessBlockID = keyof typeof messageProcessBlocksPlacementBinding.entries;

export const DEFAULT_PROCESS_BLOCK_ORDER: readonly MessageProcessBlockID[] = [
  MESSAGE_THINKING_BLOCK,
  MESSAGE_WORK_STEPS,
  MESSAGE_ANSWER_BODY,
  MESSAGE_TURN_SOURCES,
  MESSAGE_TURN_CHANGES,
];
const KNOWN_IDS = new Set<string>(DEFAULT_PROCESS_BLOCK_ORDER);

export interface ProjectedMessageProcessBlocks {
  /** Visible blocks in vertical top-to-bottom order. `core/message.answer-body` is ALWAYS present. */
  order: readonly MessageProcessBlockID[];
  showThinkingBlock: boolean;
  showWorkSteps: boolean;
  /** Host-protected: always true even if a stale or crafted placement marks answer-body hidden. */
  showAnswerBody: true;
  showTurnSources: boolean;
  showTurnChanges: boolean;
  /** True when thinking-block immediately precedes work-steps (both visible) so they can share one unified WorkGroup. */
  combineThinkingAndWork: boolean;
  /** True when the visible order matches the default top-to-bottom relative order. */
  isDefaultOrder: boolean;
}

export const DEFAULT_MESSAGE_PROCESS_BLOCKS: ProjectedMessageProcessBlocks = {
  order: DEFAULT_PROCESS_BLOCK_ORDER,
  showThinkingBlock: true,
  showWorkSteps: true,
  showAnswerBody: true,
  showTurnSources: true,
  showTurnChanges: true,
  combineThinkingAndWork: true,
  isDefaultOrder: true,
};

export function projectMessageProcessBlocks(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedMessageProcessBlocks {
  if (!placements) return DEFAULT_MESSAGE_PROCESS_BLOCKS;
  const bucket = projectUIPlacements(
    placements.layout,
    placements.recommendation,
    webUIPlacementScope(formFactor),
  ).find((item) => item.region_id === MESSAGE_PROCESS_BLOCKS_REGION);
  if (!bucket?.entries?.length) return DEFAULT_MESSAGE_PROCESS_BLOCKS;

  const visById = new Map<string, UIPlacementVisibility>();
  const present: MessageProcessBlockID[] = [];
  for (const entry of bucket.entries) {
    if (!entry.binding?.hosts.includes("web") || !entry.visibility || !KNOWN_IDS.has(entry.id)) continue;
    visById.set(entry.id, entry.visibility);
    present.push(entry.id as MessageProcessBlockID);
  }
  if (!present.length) return DEFAULT_MESSAGE_PROCESS_BLOCKS;

  const fullOrder: MessageProcessBlockID[] = [];
  const emitted = new Set<string>();
  let cursor = 0;
  for (const id of DEFAULT_PROCESS_BLOCK_ORDER) {
    if (visById.has(id)) {
      while (cursor < present.length) {
        const nextId = present[cursor++]!;
        if (emitted.has(nextId)) continue;
        emitted.add(nextId);
        fullOrder.push(nextId);
        break;
      }
    } else if (!emitted.has(id)) {
      emitted.add(id);
      fullOrder.push(id);
    }
  }
  for (const nextId of present) {
    if (!emitted.has(nextId)) {
      emitted.add(nextId);
      fullOrder.push(nextId);
    }
  }

  const showThinkingBlock = visById.get(MESSAGE_THINKING_BLOCK) !== "hidden";
  const showWorkSteps = visById.get(MESSAGE_WORK_STEPS) !== "hidden";
  const showTurnSources = visById.get(MESSAGE_TURN_SOURCES) !== "hidden";
  const showTurnChanges = visById.get(MESSAGE_TURN_CHANGES) !== "hidden";

  const order = fullOrder.filter((id) => {
    // Host-protected guard: answer-body can NEVER be hidden.
    if (id === MESSAGE_ANSWER_BODY) return true;
    return visById.get(id) !== "hidden";
  });

  const thinkIdx = order.indexOf(MESSAGE_THINKING_BLOCK);
  const workIdx = order.indexOf(MESSAGE_WORK_STEPS);
  const combineThinkingAndWork = showThinkingBlock && showWorkSteps && thinkIdx >= 0 && workIdx === thinkIdx + 1;
  const isDefaultOrder =
    order.length === DEFAULT_PROCESS_BLOCK_ORDER.length &&
    order.every((id, index) => id === DEFAULT_PROCESS_BLOCK_ORDER[index]);

  if (isDefaultOrder) return DEFAULT_MESSAGE_PROCESS_BLOCKS;

  return {
    order,
    showThinkingBlock,
    showWorkSteps,
    showAnswerBody: true,
    showTurnSources,
    showTurnChanges,
    combineThinkingAndWork,
    isDefaultOrder,
  };
}
