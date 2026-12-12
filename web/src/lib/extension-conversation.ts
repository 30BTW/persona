import { $defs } from "../../../schema/extension/workspace.schema.json";
import { isObject } from "./extension-ui-read";
import { WORKSPACE_PRESENTATIONS, type ConversationIntent } from "./extension-wire";
import { outcome, type UIActionResult } from "./extension-ui";

const scope = new RegExp($defs.ConversationScopeID.pattern);
const objectRef = new RegExp($defs.WorkspaceObjectRef.pattern);
const contextRef = new RegExp($defs.WorkspaceContextRef.pattern);
const prompt = new RegExp($defs.WorkspacePromptID.pattern);

export function readConversation(result: { conversation?: unknown; open_url?: string; push?: unknown; pop?: boolean }): ConversationIntent | undefined {
  const raw = result.conversation;
  if (result.open_url || result.push || result.pop || !isObject(raw)) return;
  if (Object.keys(raw).some((key) => !Object.hasOwn($defs.ConversationIntent.properties, key))) return;
  if (typeof raw.scope !== "string" || !scope.test(raw.scope) || typeof raw.object_ref !== "string" || !objectRef.test(raw.object_ref)) return;
  if (raw.context_ref !== undefined && (typeof raw.context_ref !== "string" || !contextRef.test(raw.context_ref))) return;
  if (raw.prompt_id !== undefined && (typeof raw.prompt_id !== "string" || !prompt.test(raw.prompt_id))) return;
  if (raw.presentation !== undefined && !WORKSPACE_PRESENTATIONS.some((value) => value === raw.presentation)) return;
  return raw as unknown as ConversationIntent;
}

export function pageOutcome(result: UIActionResult, item?: string, extension?: string): ReturnType<typeof outcome> & { conversation?: ConversationIntent } {
  if (result.conversation === undefined) return outcome(result, item, extension);
  return { view: result.view, items: result.items, toast: result.toast, reload: false, conversation: readConversation(result) };
}

export type ConversationOrigin = { manager: string; extension: string; ui: string };
export type ConversationBinding =
  | { status: "unsupported" | "unbound" | "invalidated" }
  | { status: "active" | "archived"; mid: string; sid: string };

export class ExtensionConversation {
  readonly key: string;
  private snapshot: { draft: string; binding: ConversationBinding };
  private generation = 0;
  private listeners = new Set<() => void>();

  constructor(readonly origin: ConversationOrigin, readonly intent: ConversationIntent, previous?: ExtensionConversation) {
    this.key = JSON.stringify([origin.manager, origin.extension, origin.ui, intent.scope, intent.object_ref]);
    this.snapshot = { draft: previous?.key === this.key ? previous.snapshot.draft : "", binding: { status: "unsupported" } };
  }

  getSnapshot = () => this.snapshot;
  subscribe = (listener: () => void) => {
    this.listeners.add(listener);
    return () => { this.listeners.delete(listener); };
  };

  private update(change: Partial<typeof this.snapshot>) {
    this.snapshot = { ...this.snapshot, ...change };
    this.listeners.forEach((listener) => listener());
  }

  setDraft = (draft: string) => this.update({ draft });

  async resolve(lookup: (origin: ConversationOrigin, intent: ConversationIntent) => Promise<ConversationBinding>) {
    const request = ++this.generation;
    const binding = await lookup(this.origin, this.intent);
    if (request === this.generation) this.update({ binding });
  }
}
