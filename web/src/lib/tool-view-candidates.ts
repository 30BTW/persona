// Out-of-band tool-view candidate enumeration and identity rules shared by two consumers:
// - the lazy card renderer (turn-tool-views.ts), which validates every candidate with extension-ui's readView;
// - the first-screen height estimate (turn-tool-view-estimate.ts), which only applies a cheap structural gate.
// This module stays dependency-light (no extension-ui, React or CSS): VirtualTranscriptRows is in the first-screen
// graph and must never pull the extension renderer in.
import { readPersonaToolCall } from "./persona-tool-call";
import type { Step } from "./turns";
import type { FoldToolView } from "./types";

/** Maximum declarative tool views per turn, shared by the renderer and the estimate. */
export const MAX_TURN_TOOL_VIEWS = 8;

export interface ToolViewCandidate {
  /** Identity keys from item/tool-use ids plus the list index, in render order. */
  keys: string[];
  raw: unknown;
  /** The tool name the renderer would display (resolved through the Persona MCP wrapper), when known. */
  rawTool?: string;
}

function foldKeys(tv: FoldToolView, fallback: string, index: number): string[] {
  const keys: string[] = [];
  if (tv.item_id) keys.push(`i:${tv.item_id}#${index}`);
  if (tv.tool_use_id) keys.push(`t:${tv.tool_use_id}#${index}`);
  if (!keys.length) keys.push(`f:${fallback}#${index}`);
  return keys;
}

function toolKeys(itemId: string | undefined, callId: string | undefined, fallback: string, index: number): string[] {
  const keys: string[] = [];
  if (itemId) keys.push(`i:${itemId}#${index}`);
  if (callId) keys.push(`t:${callId}#${index}`);
  if (!keys.length) keys.push(`s:${fallback}#${index}`);
  return keys;
}

/** Candidates in render order: folded-history views first, then each tool result's views. The list index is the
 *  position inside that step's own array, so the same wire item across a fold and its live result shares keys. */
export function* toolViewCandidates(steps: readonly Step[]): Generator<ToolViewCandidate> {
  for (const step of steps) {
    if (step.kind === "fold") {
      const list = step.item.fold?.tool_views ?? [];
      for (let i = 0; i < list.length; i++) {
        const entry = list[i];
        if (!entry || typeof entry !== "object") continue;
        yield { keys: foldKeys(entry, step.id, i), raw: entry.view, rawTool: entry.tool };
      }
      continue;
    }
    if (step.kind === "tool") {
      const result = step.result;
      if (!result || !Array.isArray(result.tool_views) || !result.tool_views.length) continue;
      const rawTool = readPersonaToolCall(step.use).name || result.tool_name;
      for (let i = 0; i < result.tool_views.length; i++) {
        yield {
          keys: toolKeys(result.id, result.tool_use_id ?? step.use.tool_use_id, step.id, i),
          raw: result.tool_views[i],
          rawTool,
        };
      }
    }
  }
}

/** True when a candidate shares an identity key with an already accepted (valid, drawn) candidate. */
export function hasAcceptedToolViewKey(keys: readonly string[], seen: ReadonlySet<string>): boolean {
  return keys.some((key) => seen.has(key));
}

/** Remember every identity key of a candidate that passed validation. Keys are marked only after acceptance so an
 *  invalid first candidate does not suppress a later valid entry with the same identity. */
export function rememberToolViewKeys(keys: readonly string[], seen: Set<string>): void {
  for (const key of keys) seen.add(key);
}
