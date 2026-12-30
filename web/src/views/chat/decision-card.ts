import { createContext, useContext, useState, type ReactNode } from "react";
import { readEditorCardDraft, writeEditorCardDraft } from "../../lib/card-drafts";
import type { PlanNote } from "../../lib/plan-review";
import type { PermissionContext } from "../../lib/permission-context";
import type { Interaction } from "../../lib/types";

export type QuestionDraft = { version: string; page: number; picks: Record<number, string[]>; custom: Record<number, string> };
export type EditorDraft = { version: string; open: boolean; text: string; planNotes?: readonly PlanNote[]; attempt?: { text: string; id: string }; sending?: boolean };
export type EditorChange = (next?: EditorDraft, expected?: EditorDraft) => void;
export type DecisionEditor = { value: EditorDraft; change: EditorChange };

/** A revised plan or an unavailable clarification must not inherit the earlier editor. */
export function editorVersion(ix: Interaction): string | undefined {
  if (ix.kind === "plan") return `${ix.created_at ?? ""}\0${ix.plan ?? ""}`;
  if (ix.kind === "permission" && ix.can_clarify) return ix.created_at ?? "";
}

/** The one mounted interaction in the assistant's decision pager. */
export const DecisionCardContext = createContext<{
  interaction: Interaction;
  task: boolean;
  drafts: Map<string, QuestionDraft>;
  editor?: EditorDraft;
  edit: EditorChange;
  navigation?: ReactNode;
  /** What `navigation` does: the cards list it in their ⋯ (#23278, #23279); `navigation` is the button for a card that
   *  cannot take it (one drawn by a module, or one that cannot be answered here: its ⋯ is off with its answers). */
  viewSource?: () => void;
  /** Where the card stands in the run, "‹ 2 / 5 ›" with its arrows, for the card's header (#23279). */
  position?: ReactNode;
  /** The task the card is for, as its header's source (#23279). */
  source?: string;
  /** The transcript-derived background for a permission card, when the dock has the conversation items. */
  permissionContext?: PermissionContext;
  onCollapse?: () => void;
  skipHint?: string;
} | null>(null);

function persistedEditorDraft(ix: Interaction | undefined, version: string): EditorDraft | undefined {
  if (!ix) return undefined;
  const saved = readEditorCardDraft(ix, version);
  if (!saved) return undefined;
  return { version: saved.version, open: saved.open, text: saved.text, ...(saved.planNotes?.length ? { planNotes: saved.planNotes } : {}) };
}

export function useDecisionEditor(version: string, ix?: Interaction): DecisionEditor {
  const pager = useContext(DecisionCardContext);
  const [local, setLocal] = useState<EditorDraft | undefined>(() => (pager ? undefined : persistedEditorDraft(ix, version)));
  const [localKey, setLocalKey] = useState(() => (ix ? `${ix.id}\0${version}` : version));
  const nextLocalKey = ix ? `${ix.id}\0${version}` : version;
  if (!pager && localKey !== nextLocalKey) {
    setLocalKey(nextLocalKey);
    setLocal(persistedEditorDraft(ix, version));
  }
  const stored = pager ? (pager.editor ?? persistedEditorDraft(ix ?? pager.interaction, version)) : local;
  const change: EditorChange = pager
    ? (next, expected) => {
      pager.edit(next, expected);
    }
    : (next, expected) => {
      setLocal((before) => {
        if (expected && before !== expected) return before;
        if (ix) writeEditorCardDraft(ix, next ? { version: next.version, open: next.open, text: next.text, planNotes: next.planNotes } : undefined);
        return next;
      });
    };
  return {
    value: stored?.version === version ? stored : { version, open: false, text: "" },
    change,
  };
}
