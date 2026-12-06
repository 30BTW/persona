// Lazy-loaded unified ModelPanel overlay for custom extension Web bundle risk review (#24146).
// Wraps Persona's shared `ModelPanel` so owners pick isolated reviewer Agent/API, model, and reasoning effort
// with the exact same 3-column interaction as main chat.
import { useCallback, useEffect, useMemo } from "react";
import {
  reviewOptionLauncher,
  type WebBundleReviewOption,
  type WebBundleReviewerSelection,
} from "../../lib/extension-web-bundle";
import type { PanelConfig, PanelOverride } from "../../lib/model-panel";
import { modelList, readModels, useModelLists } from "../../lib/session-models";
import {
  webBundleReviewerFromConfig,
  webBundleReviewerWithEffort,
  webBundleReviewPanel,
} from "../../lib/web-bundle-review-panel";
import { ModelPanel } from "../../ui/model-panel/ModelPanel";

export interface WebBundleReviewModelPanelProps {
  anchor: HTMLElement;
  options: readonly WebBundleReviewOption[];
  selection?: WebBundleReviewerSelection;
  onSelect: (reviewer: WebBundleReviewerSelection) => void;
  onResetToDefault: () => void;
  onClose: () => void;
}

export function WebBundleReviewModelPanel({
  anchor,
  options,
  selection,
  onSelect,
  onResetToDefault,
  onClose,
}: WebBundleReviewModelPanelProps) {
  const catalogVersion = useModelLists();

  // Refresh live model lists for local launchers (`machine_id` present and `!direct`) when opened.
  useEffect(() => {
    const activeProvider = selection?.provider;
    for (const opt of options) {
      const launcher = reviewOptionLauncher(opt);
      if (launcher && opt.machine_id) {
        void readModels(opt.machine_id, launcher, {
          purpose: "assistant",
          again: true,
          first: opt.provider === activeProvider,
        });
      }
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps -- refresh once per panel opening
  }, []);

  const listOf = useCallback(
    (machineId: string, launcher: string) => modelList(machineId, launcher, "assistant"),
    [],
  );

  const { providers, state, follow } = useMemo(
    () => webBundleReviewPanel(options, selection, listOf),
    // eslint-disable-next-line react-hooks/exhaustive-deps -- `catalogVersion` tracks live `modelList` updates
    [options, selection, listOf, catalogVersion],
  );

  const handlePick = useCallback(async (config: PanelConfig): Promise<boolean> => {
    const next = webBundleReviewerFromConfig(config, options, listOf);
    if (!next) return false;
    onSelect(next);
    return true;
  }, [options, listOf, onSelect]);

  const handleApplyCurrent = useCallback(async (patch: PanelOverride): Promise<boolean> => {
    if (patch.effort === undefined) return false;
    const currentSelection: WebBundleReviewerSelection | undefined = selection ?? (state.current
      ? webBundleReviewerFromConfig(state.current, options, listOf) ?? undefined
      : undefined);
    const next = webBundleReviewerWithEffort(currentSelection, patch.effort, options, listOf);
    if (!next) return false;
    onSelect(next);
    return true;
  }, [selection, state.current, options, listOf, onSelect]);

  const handleReload = useCallback((providerId: string) => {
    const opt = options.find((o) => o.provider === providerId);
    const launcher = reviewOptionLauncher(opt);
    if (launcher && opt?.machine_id) {
      void readModels(opt.machine_id, launcher, {
        purpose: "assistant",
        refresh: true,
        first: true,
      });
    }
  }, [options]);

  return (
    <ModelPanel
      anchor={anchor}
      onClose={onClose}
      providers={providers}
      state={state}
      scope="assistant"
      initialView="routes"
      onPick={handlePick}
      onApplyCurrent={handleApplyCurrent}
      onReload={handleReload}
      follow={follow ? {
        ...follow,
        onFollow: () => {
          onResetToDefault();
          return true;
        },
      } : undefined}
    />
  );
}
