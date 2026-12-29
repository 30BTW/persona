// Out-of-band declarative views attached by tool calls in a turn (#14730): read from Fold.tool_views on
// folded history and ToolResult.tool_views on expanded/live steps, deduplicated in turn order and capped per
// turn. Model runtimes never receive these views (docs/SUPER_RULES.md, rule 2).
import { readView, type UIView } from "./extension-ui";
import { toolDisplayName, type Step } from "./turns";
import {
  hasAcceptedToolViewKey,
  MAX_TURN_TOOL_VIEWS,
  rememberToolViewKeys,
  toolViewCandidates,
} from "./tool-view-candidates";

export interface TurnToolView {
  id: string;
  tool?: string;
  owner: string;
  view: UIView;
}

function hasDrawableContent(view: UIView): boolean {
  return view.sections.some((s) => s.items.length > 0 || Boolean(s.footer) || Boolean(s.more));
}

function parseToolView(raw: unknown): UIView | null {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return null;
  try {
    const view = readView(raw, { html: false });
    if (hasDrawableContent(view)) return view;
  } catch {
    return null;
  }
  return null;
}

export function turnToolViews(steps: readonly Step[], mid = "", sid = ""): TurnToolView[] {
  const out: TurnToolView[] = [];
  const seen = new Set<string>();

  for (const candidate of toolViewCandidates(steps)) {
    if (out.length >= MAX_TURN_TOOL_VIEWS) break;
    if (hasAcceptedToolViewKey(candidate.keys, seen)) continue;
    const view = parseToolView(candidate.raw);
    if (!view) continue;
    rememberToolViewKeys(candidate.keys, seen);
    const id = candidate.keys[0]!;
    const tool = candidate.rawTool ? toolDisplayName(candidate.rawTool) : undefined;
    out.push({
      id,
      ...(tool ? { tool } : {}),
      owner: `chat-tool:${mid}/${sid}/${id}`,
      view,
    });
  }
  return out;
}
