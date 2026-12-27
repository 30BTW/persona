// Derives the task stage strip from observed facts, with the prose-derived hub stage as fallback (#44781).
//
// The hub keeps `stage` parsed from agent replies, while `pr_status` / `other_prs` / `delivery` carry real
// observations from the code host and the delivery gate. The strip must follow the observations: an approved,
// green or merged PR and a delivered change advance it even when the agent never wrote the stage word.
//
// The derivation only ever moves forward: a newer observation cannot pull a later recorded stage back, and stale
// facts are still monotonic. General work and tasks without any stage evidence draw no strip, exactly as before.
import { TODO_STAGES, todoStageIndex } from "./todo-stage";
import type { PRFacts, TodoDelivery } from "./todos";

export interface ObservedStageInput {
  /** Hub stage parsed from agent replies (`plan` … `verify`); absent on older hubs. */
  stage?: string | null;
  /** `"code"` draws the six steps; `"general"` hides them; unknown kinds keep the legacy behavior. */
  stage_kind?: string | null;
  /** The PR/MR the hub read from the task's replies. */
  pr_url?: string | null;
  /** Fresh observational facts of the current PR. */
  pr_status?: PRFacts | null;
  /** Facts of the task's earlier PRs, newest first. */
  other_prs?: PRFacts[] | null;
  /** Delivery-gate state: pr / merged / off / live / none. */
  delivery?: TodoDelivery | null;
  /** Hub-computed terminal ending with nothing left to deploy. */
  stage_done?: boolean | null;
}

export interface ObservedStage {
  /** The effective stage key (`TODO_STAGES`); `null` when no strip should be drawn. */
  stage: string | null;
  /** Position in the six steps, or -1 when there is none. */
  index: number;
  /** PR/MR URL to link independently of the steps. */
  prURL: string | null;
  /** Finish the bar with Done after the steps reached. */
  done: boolean;
}

const indexOf = (key: string): number => TODO_STAGES.indexOf(key as (typeof TODO_STAGES)[number]);

function raise(current: number, key: string): number {
  const next = indexOf(key);
  return next > current ? next : current;
}

/** An open PR whose review and checks allow merging: no requested changes, failure, pending checks or conflicts. */
function readyToMerge(pr: PRFacts): boolean {
  return (
    !pr.draft &&
    pr.review === "approved" &&
    !pr.conflicts &&
    pr.checks !== "failure" &&
    pr.checks !== "pending"
  );
}

/**
 * Combine the legacy prose stage with PR and delivery observations. `done` also honors the hub's `stage_done`
 * (closed with nothing left to deploy), which the terminal task phase alone does not always imply.
 */
export function observedTodoStage(input: ObservedStageInput): ObservedStage {
  const facts: PRFacts[] = [input.pr_status, ...(input.other_prs ?? [])].filter(
    (pr): pr is PRFacts => Boolean(pr && typeof pr.url === "string" && pr.url),
  );
  // The detail row carries the current PR URL separately; fall back to the newest observed PR when only the
  // observations are present (earlier PRs are listed newest first).
  const prURL = input.pr_status?.url || input.pr_url || facts[0]?.url || null;
  if (input.stage_kind === "general") {
    // General work never draws the six steps, but a known PR link stays available (TodoStageBar).
    return { stage: null, index: -1, prURL, done: false };
  }

  let index = todoStageIndex(input.stage);
  // Several PRs can span one task (#7935): any open one keeps the work at review until every open PR is ready.
  // Earlier merged PRs only count when nothing is open, so an old merge cannot advance a newer follow-up PR.
  const open = facts.filter((pr) => pr.state === "open");
  if (open.length > 0) {
    if (open.some((pr) => pr.draft)) index = raise(index, "develop");
    else if (open.every(readyToMerge)) index = raise(index, "merge");
    else index = raise(index, "review");
  } else if (facts.some((pr) => pr.state === "merged")) {
    index = raise(index, "merge");
  }

  switch (input.delivery?.state) {
    case "pr":
      index = raise(index, "review");
      break;
    case "merged":
      index = raise(index, "merge");
      break;
    case "off":
    case "live":
      // Deployed (and possibly checked); the final Verified step still needs an explicit acceptance/stage.
      index = raise(index, "deploy");
      break;
    default:
      break;
  }

  return {
    stage: index >= 0 ? TODO_STAGES[index] : null,
    index,
    prURL,
    done: Boolean(input.stage_done),
  };
}
