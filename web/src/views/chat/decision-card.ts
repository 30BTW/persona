import { createContext, useContext, useState, type ReactNode } from "react";
import type { Interaction } from "../../lib/types";

export type QuestionDraft = { version: string; page: number; picks: Record<number, string[]>; custom: Record<number, string> };
export type EditorDraft = { version: string; open: boolean; text: string; attempt?: { text: string; id: string }; sending?: boolean };
export type EditorChange = (next?: EditorDraft, expected?: EditorDraft) => void;
export type DecisionEditor = { value: EditorDraft; change: EditorChange };

/** A revised plan or an unavailable clarification must not inherit the earlier editor. */
export function editorVersion(ix: Interaction): string | undefined {
  if (ix.kind === "plan") return ix.plan ?? "";
  if (ix.kind === "permission" && ix.can_clarify) return ix.created_at ?? "";
}

/** The one mounted interaction in the assistant's decision pager. Drafts live only in this chat's dock. */
export const DecisionCardContext = createContext<{
  interaction: Interaction;
  task: boolean;
  drafts: Map<string, QuestionDraft>;
  editor?: EditorDraft;
  edit: EditorChange;
  navigation?: ReactNode;
  /** What `navigation` does, for a card that lists it in its ⋯ menu instead of drawing the button (a question, #23278). */
  viewSource?: () => void;
  onCollapse?: () => void;
  skipHint?: string;
} | null>(null);

export function useDecisionEditor(version: string): DecisionEditor {
  const pager = useContext(DecisionCardContext);
  const [local, setLocal] = useState<EditorDraft>();
  const stored = pager ? pager.editor : local;
  return {
    value: stored?.version === version ? stored : { version, open: false, text: "" },
    change: pager?.edit ?? ((next, expected) => setLocal((before) => expected && before !== expected ? before : next)),
  };
}
