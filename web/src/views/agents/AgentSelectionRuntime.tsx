// Lazy sibling runtime for Agent multi-select: mounted only after the user clicks "Select",
// pushing its live controller to the stable outer AgentSelectionContext.Provider without remounting the list.
import { useEffect, useMemo, useRef, type RefObject } from "react";
import { useAgentSelectionState, type AgentSelectionController } from "../../lib/agent-selection";
import type { Session } from "../../lib/types";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { AgentSelectionBar } from "./AgentSelectionBar";

export interface AgentSelectionRuntimeProps {
  initial: Session | null;
  onConsumedInitial: () => void;
  onController: (controller: AgentSelectionController | null) => void;
  disabled?: boolean;
  visibleSessions?: readonly Session[];
  scopeKey?: string;
  containerRef?: RefObject<HTMLElement | null>;
  compact?: boolean;
}

export function AgentSelectionRuntime({
  initial,
  onConsumedInitial,
  onController,
  disabled,
  visibleSessions,
  scopeKey,
  containerRef,
  compact,
}: AgentSelectionRuntimeProps) {
  const base = useAgentSelectionState({ disabled, visibleSessions, scopeKey });
  const enterRef = useRef(base.enter);
  enterRef.current = base.enter;

  const selection = useMemo<AgentSelectionController>(() => ({
    ...base,
    onRowKey: (e, s) => {
      if (e.key !== " " && e.key !== "Enter") return;
      e.preventDefault();
      e.stopPropagation();
      base.toggle(s);
    },
    checkBox: (checked, topOffset = false) => (
      <span
        aria-hidden
        data-agent-select-checkbox={checked ? "checked" : "unchecked"}
        className={cx(
          "flex size-4 shrink-0 items-center justify-center rounded-[4px] border transition-colors",
          topOffset && "mt-0.5",
          checked ? "border-accent bg-accent text-white" : "border-line-strong bg-surface",
        )}
      >
        {checked && <Icon name="check" size={11} stroke={2.6} />}
      </span>
    ),
  }), [base]);

  useEffect(() => {
    onController(selection);
  }, [onController, selection]);

  useEffect(() => () => { onController(null); }, [onController]);

  useEffect(() => {
    if (!initial) return;
    enterRef.current(initial);
    onConsumedInitial();
  }, [initial, onConsumedInitial]);

  return <AgentSelectionBar selection={selection} containerRef={containerRef} compact={compact} />;
}
