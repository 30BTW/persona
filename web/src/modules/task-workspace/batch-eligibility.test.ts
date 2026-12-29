import { describe, expect, it } from "vitest";
import type {
  WorkspaceDecisionAsk,
  WorkspaceDecisionOption,
  WorkspaceDecisionReceipt,
  WorkspacePendingDecision,
} from "./api";
import {
  defaultWorkspaceBatchPolicy,
  workspaceBatchAnswers,
  workspaceBatchEligibility,
  workspaceItemSelected,
  workspacePruneSelection,
  workspaceSelectableTaskIds,
  workspaceSelectedItems,
  workspaceSharedBatchOptions,
  workspaceToggleSelection,
  workspaceToggleSelectionMany,
  type WorkspaceBatchPolicy,
  type WorkspaceBatchSelectionFence,
} from "./batch-eligibility";

function opt(label: string, withPermission = false): WorkspaceDecisionOption {
  return withPermission
    ? {
        label,
        execution_permission: {
          mode: "auto",
          source: "agent",
          allowed_modes: ["auto"],
        } as never,
      }
    : { label };
}

function makeItem(
  id: string,
  overrides: Partial<WorkspaceDecisionAsk> = {},
  rawAsk?: Record<string, unknown> | null,
): WorkspacePendingDecision {
  const ask =
    rawAsk === null
      ? undefined
      : {
          verdict: "needs_user",
          asked_at: "2026-12-01T10:00:00Z",
          ...overrides,
          ...(rawAsk ?? {}),
        };
  return {
    task_id: id,
    ask_id: `ask-${id}`,
    asked_at: "2026-12-01T10:00:00Z",
    ask: ask as WorkspaceDecisionAsk,
  };
}

function specRisk(item: WorkspacePendingDecision): "safe" | "open" {
  return item.ask?.risk === "safe" ? "safe" : "open";
}

function specHasPermission(item: WorkspacePendingDecision): boolean {
  return (item.ask?.options ?? []).some((option) => Boolean(option.execution_permission));
}

function specBatchable(item: WorkspacePendingDecision): boolean {
  return specRisk(item) === "safe" && !specHasPermission(item);
}

function specQuickLabels(item: WorkspacePendingDecision): string[] {
  if (!specBatchable(item)) return [];
  const recommend = item.ask?.recommend;
  if (!recommend) return [];
  return (item.ask?.options ?? []).filter((option) => option.label === recommend).map((option) => option.label);
}

function specSharedOptions(items: readonly WorkspacePendingDecision[]): string[] {
  if (items.length === 0) return [];
  if (!items.every(specBatchable)) return [];
  let labels: string[] | null = null;
  for (const item of items) {
    const current = specQuickLabels(item);
    labels = labels === null ? [...current] : labels.filter((label) => current.includes(label));
  }
  return labels ?? [];
}

function selectionSnapshot(
  selection: ReadonlyMap<string, WorkspaceBatchSelectionFence>,
): [string, WorkspaceBatchSelectionFence][] {
  return [...selection.entries()].sort(([a], [b]) => a.localeCompare(b));
}

function selectionKeys(selection: ReadonlyMap<string, WorkspaceBatchSelectionFence>): string[] {
  return selectionSnapshot(selection).map(([id]) => id);
}

function specItemSelected(
  selection: ReadonlyMap<string, WorkspaceBatchSelectionFence>,
  item: WorkspacePendingDecision,
): boolean {
  const fence = selection.get(item.task_id);
  return Boolean(
    fence &&
      specBatchable(item) &&
      fence.ask_id === item.ask_id &&
      fence.asked_at === item.asked_at,
  );
}

function specPruneSelection(
  selection: ReadonlyMap<string, WorkspaceBatchSelectionFence>,
  items: readonly WorkspacePendingDecision[],
): Map<string, WorkspaceBatchSelectionFence> {
  const itemById = new Map<string, WorkspacePendingDecision>();
  for (const item of items) {
    if (!itemById.has(item.task_id)) itemById.set(item.task_id, item);
  }
  const kept = new Map<string, WorkspaceBatchSelectionFence>();
  for (const [id, fence] of selection) {
    const item = itemById.get(id);
    if (!item || !specItemSelected(selection, item)) continue;
    if (fence.ask_id !== item.ask_id || fence.asked_at !== item.asked_at) continue;
    kept.set(id, fence);
  }
  return kept;
}

describe("workspaceBatchEligibility", () => {
  it("only treats an exact safe risk without execution permission as batchable", () => {
    const safe = makeItem("safe", {
      risk: "safe",
      recommend: "Wait",
      options: [opt("Ship now"), opt("Wait")],
    });
    const safeEligibility = workspaceBatchEligibility(safe);
    expect(safeEligibility.risk).toBe("safe");
    expect(safeEligibility.batchable).toBe(true);
    expect(safeEligibility.blockReason).toBeNull();
    expect(safeEligibility.quickOptions.map((option) => option.label)).toEqual(["Wait"]);

    const unsafeItems = [
      ["missing", makeItem("missing", { recommend: "Wait", options: [opt("Wait")] })],
      ["unknown", makeItem("unknown", { risk: "pending", recommend: "Wait", options: [opt("Wait")] })],
      ["uppercase", makeItem("uppercase", { risk: "SAFE", recommend: "Wait", options: [opt("Wait")] })],
      ["empty", makeItem("empty", { risk: "", recommend: "Wait", options: [opt("Wait")] })],
      ["no-ask", makeItem("no-ask", {}, null)],
    ] as const;
    for (const [label, item] of unsafeItems) {
      const eligibility = workspaceBatchEligibility(item);
      expect(eligibility.risk, label).toBe("open");
      expect(eligibility.batchable, label).toBe(false);
      expect(eligibility.blockReason, label).toBe("risk_open");
      expect(eligibility.quickOptions, label).toEqual([]);
    }

    const permission = makeItem("permission", {
      risk: "safe",
      recommend: "Wait",
      options: [opt("Start fixes", true), opt("Wait")],
    });
    const permissionEligibility = workspaceBatchEligibility(permission);
    expect(permissionEligibility.risk).toBe("safe");
    expect(permissionEligibility.batchable).toBe(false);
    expect(permissionEligibility.blockReason).toBe("execution_permission");
    expect(permissionEligibility.quickOptions).toEqual([]);
  });

  it("allows only options matching ask.recommend in quick batch actions", () => {
    const noRecommend = makeItem("no-recommend", {
      risk: "safe",
      options: [opt("Ship now"), opt("Wait")],
    });
    expect(workspaceBatchEligibility(noRecommend).quickOptions).toEqual([]);

    const mismatch = makeItem("mismatch", {
      risk: "safe",
      recommend: "Later",
      options: [opt("Ship now"), opt("Wait")],
    });
    expect(workspaceBatchEligibility(mismatch).quickOptions).toEqual([]);

    const match = makeItem("match", {
      risk: "safe",
      recommend: "Wait",
      options: [opt("Ship now"), opt("Wait"), opt("Later")],
    });
    expect(workspaceBatchEligibility(match).quickOptions.map((option) => option.label)).toEqual(["Wait"]);

    const noOptions = makeItem("no-options", { risk: "safe", recommend: "Wait" });
    expect(workspaceBatchEligibility(noOptions).batchable).toBe(true);
    expect(workspaceBatchEligibility(noOptions).quickOptions).toEqual([]);
  });

  it("builds fenced answers with expected_ask_id and expected_asked_at", () => {
    const items = [makeItem("a", { risk: "safe" }), makeItem("b", { risk: "safe" })];
    expect(workspaceBatchAnswers(items, { option: " Wait ", reply: "  " })).toEqual([
      {
        task_id: "a",
        expected_ask_id: "ask-a",
        expected_asked_at: "2026-12-01T10:00:00Z",
        option: "Wait",
      },
      {
        task_id: "b",
        expected_ask_id: "ask-b",
        expected_asked_at: "2026-12-01T10:00:00Z",
        option: "Wait",
      },
    ]);
    expect(workspaceBatchAnswers(items, { reply: " ok " })).toEqual([
      {
        task_id: "a",
        expected_ask_id: "ask-a",
        expected_asked_at: "2026-12-01T10:00:00Z",
        reply: "ok",
      },
      {
        task_id: "b",
        expected_ask_id: "ask-b",
        expected_asked_at: "2026-12-01T10:00:00Z",
        reply: "ok",
      },
    ]);
  });
});

describe("workspace batch selection", () => {
  const items = [
    makeItem("safe_a", { risk: "safe", recommend: "Wait", options: [opt("Ship"), opt("Wait")] }),
    makeItem("open_b", { risk: "open", recommend: "Wait", options: [opt("Ship"), opt("Wait")] }),
    makeItem("missing_c", { recommend: "Wait", options: [opt("Wait")] }),
    makeItem("perm_d", { risk: "safe", options: [opt("Go", true), opt("Wait")] }),
    makeItem("safe_e", { risk: "safe", recommend: "Ship", options: [opt("Ship"), opt("Wait")] }),
  ];

  it("selectable ids skip open, missing-risk, and permission-blocked items", () => {
    expect(workspaceSelectableTaskIds(items)).toEqual(["safe_a", "safe_e"]);
  });

  it("toggling an item refuses blocked items and toggles only eligible ones", () => {
    expect(selectionKeys(workspaceToggleSelection(new Map(), "open_b", items))).toEqual([]);
    expect(selectionKeys(workspaceToggleSelection(new Map(), "missing_c", items))).toEqual([]);
    expect(selectionKeys(workspaceToggleSelection(new Map(), "perm_d", items))).toEqual([]);
    const selected = workspaceToggleSelection(new Map(), "safe_a", items);
    expect(selectionKeys(selected)).toEqual(["safe_a"]);
    expect(selected.get("safe_a")).toEqual({
      ask_id: "ask-safe_a",
      asked_at: "2026-12-01T10:00:00Z",
    });
    expect(selectionKeys(workspaceToggleSelection(selected, "safe_a", items))).toEqual([]);
  });

  it("group select and select-all skip open items and deselect only eligible ids", () => {
    const allIds = items.map((item) => item.task_id);
    const selected = workspaceToggleSelectionMany(new Map(), allIds, items);
    expect(selectionKeys(selected)).toEqual(["safe_a", "safe_e"]);

    const cleared = workspaceToggleSelectionMany(selected, allIds, items);
    expect(selectionKeys(cleared)).toEqual([]);

    const group = workspaceToggleSelectionMany(new Map(), ["safe_a", "open_b", "missing_c"], items);
    expect(selectionKeys(group)).toEqual(["safe_a"]);

    const partial = workspaceToggleSelectionMany(
      workspaceToggleSelection(new Map(), "safe_e", items),
      ["safe_a", "open_b"],
      items,
    );
    expect(selectionKeys(partial)).toEqual(["safe_a", "safe_e"]);
  });

  it("prunes stale selections that are no longer batchable", () => {
    const selected = new Map<string, WorkspaceBatchSelectionFence>([
      ["safe_a", { ask_id: "ask-safe_a", asked_at: "2026-12-01T10:00:00Z" }],
      ["open_b", { ask_id: "ask-open_b", asked_at: "2026-12-01T10:00:00Z" }],
      ["missing_c", { ask_id: "ask-missing_c", asked_at: "2026-12-01T10:00:00Z" }],
      ["perm_d", { ask_id: "ask-perm_d", asked_at: "2026-12-01T10:00:00Z" }],
    ]);
    expect(selectionKeys(workspacePruneSelection(selected, items))).toEqual(["safe_a"]);
  });

  it("prunes selections when ask_id or asked_at changes on refresh", () => {
    const before = makeItem("round", {
      risk: "safe",
      recommend: "Wait",
      options: [opt("Wait")],
    });
    const selected = workspaceToggleSelection(new Map(), "round", [before]);
    expect(selectionKeys(selected)).toEqual(["round"]);

    const nextRound = { ...before, ask_id: "ask-round-2" };
    expect(selectionKeys(workspacePruneSelection(selected, [nextRound]))).toEqual([]);
    expect(workspaceSelectedItems(selected, [nextRound])).toEqual([]);

    const nextAskedAt = { ...before, asked_at: "2026-12-01T11:00:00Z" };
    expect(selectionKeys(workspacePruneSelection(selected, [nextAskedAt]))).toEqual([]);

    const unchanged = { ...before, ask: { ...before.ask, summary: "updated copy" } };
    expect(selectionKeys(workspacePruneSelection(selected, [unchanged]))).toEqual(["round"]);
    expect(workspaceItemSelected(selected, unchanged)).toBe(true);
    expect(workspaceSelectedItems(selected, [unchanged]).map((item) => item.task_id)).toEqual(["round"]);
  });

  it("shared options require a recommended option common to every selected item", () => {
    expect(workspaceSharedBatchOptions([])).toEqual([]);
    expect(workspaceSharedBatchOptions([items[0], items[4]])).toEqual([]);
    const same = makeItem("safe_f", { risk: "safe", recommend: "Wait", options: [opt("Wait")] });
    expect(workspaceSharedBatchOptions([items[0], same])).toEqual(["Wait"]);
    expect(workspaceSharedBatchOptions([items[0], items[1]])).toEqual([]);
  });
});

describe("defaultWorkspaceBatchPolicy", () => {
  it("refreshes after a receipt, never replays, and blocks a second in-flight submit", () => {
    const staleReceipt: WorkspaceDecisionReceipt = {
      succeeded: 0,
      failed: 1,
      results: [
        {
          task_id: "safe_a",
          ok: false,
          error: { status: 409, code: "ask_stale", message: "stale ask" },
        },
      ],
    };
    const sent = workspaceBatchAnswers([makeItem("safe_a", { risk: "safe" })], { option: "Wait" });
    const followUp = defaultWorkspaceBatchPolicy.followUpAfterReceipt(staleReceipt, sent);
    expect(followUp.refresh).toBe(true);
    expect(followUp.replay).toEqual([]);
    expect(defaultWorkspaceBatchPolicy.allowSubmit(false)).toBe(true);
    expect(defaultWorkspaceBatchPolicy.allowSubmit(true)).toBe(false);
  });
});

function mulberry32(seed: number): () => number {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

const PROPERTY_ITEMS: WorkspacePendingDecision[] = [
  makeItem("p_safe_wait", { risk: "safe", recommend: "Wait", options: [opt("Ship"), opt("Wait")] }),
  makeItem("p_safe_ship", { risk: "safe", recommend: "Ship", options: [opt("Ship"), opt("Wait")] }),
  makeItem("p_safe_no_rec", { risk: "safe", options: [opt("Ship"), opt("Wait")] }),
  makeItem("p_safe_empty", { risk: "safe", recommend: "Wait" }),
  makeItem("p_open", { risk: "open", recommend: "Wait", options: [opt("Ship"), opt("Wait")] }),
  makeItem("p_missing", { recommend: "Wait", options: [opt("Ship"), opt("Wait")] }),
  makeItem("p_unknown", { risk: "pending", recommend: "Wait", options: [opt("Wait")] }),
  makeItem("p_perm", { risk: "safe", recommend: "Wait", options: [opt("Go", true), opt("Wait")] }),
  makeItem("p_mismatch", { risk: "safe", recommend: "Later", options: [opt("Ship"), opt("Wait")] }),
];

describe("batch eligibility state-machine property checks", () => {
  it("matches an independent spec oracle across bounded fixed-seed runs", () => {
    const hits = {
      missing_risk: 0,
      unknown_risk: 0,
      safe_batchable: 0,
      open_blocked: 0,
      permission_blocked: 0,
      recommended: 0,
      no_recommend: 0,
      group_with_open: 0,
      select_all_with_open: 0,
      prune_removed: 0,
      toggle_open_noop: 0,
      submit_checked: 0,
      risk_changed_pruned: 0,
      ask_id_changed_pruned: 0,
      asked_at_changed_pruned: 0,
      selection_kept_on_refresh: 0,
    };

    for (let seed = 1; seed <= 24; seed++) {
      const rand = mulberry32(0x9e3779b9 ^ seed);
      let roundCounter = 1;
      const baseTime = Date.parse("2026-12-01T10:00:00Z");
      let active: WorkspacePendingDecision[] = PROPERTY_ITEMS.map((item) => ({
        ...item,
        ask: {
          ...item.ask,
          options: item.ask?.options?.map((option) => ({ ...option })),
        },
      }));
      let selected: ReadonlyMap<string, WorkspaceBatchSelectionFence> = new Map();
      let oracleSelected = new Map<string, WorkspaceBatchSelectionFence>();

      const refreshPrune = (kind: "risk" | "ask_id" | "asked_at" | "benign") => {
        const before = oracleSelected.size;
        oracleSelected = specPruneSelection(oracleSelected, active);
        selected = workspacePruneSelection(selected, active);
        expect(selectionSnapshot(selected)).toEqual(selectionSnapshot(oracleSelected));
        if (before > oracleSelected.size) {
          if (kind === "risk") hits.risk_changed_pruned++;
          else if (kind === "ask_id") hits.ask_id_changed_pruned++;
          else if (kind === "asked_at") hits.asked_at_changed_pruned++;
        }
        if (kind === "benign" && before > 0 && oracleSelected.size === before) {
          hits.selection_kept_on_refresh++;
        }
      };

      const pickTarget = () => {
        const selectedIds = [...oracleSelected.keys()];
        if (selectedIds.length > 0) {
          const targetId = selectedIds[Math.floor(rand() * selectedIds.length)];
          return active.find((item) => item.task_id === targetId)!;
        }
        return active[Math.floor(rand() * active.length)];
      };

      for (let step = 0; step < 120; step++) {
        for (const item of active) {
          const got = workspaceBatchEligibility(item);
          const risk = specRisk(item);
          const batchable = specBatchable(item);
          expect(got.risk).toBe(risk);
          expect(got.batchable).toBe(batchable);
          expect(got.blockReason).toBe(
            risk !== "safe" ? "risk_open" : specHasPermission(item) ? "execution_permission" : null,
          );
          expect(got.quickOptions.map((option) => option.label)).toEqual(specQuickLabels(item));
          if (risk !== "safe" && !item.ask?.risk) hits.missing_risk++;
          if (risk !== "safe" && item.ask?.risk && item.ask.risk !== "safe") hits.unknown_risk++;
          if (batchable) hits.safe_batchable++;
          if (got.blockReason === "risk_open") hits.open_blocked++;
          if (got.blockReason === "execution_permission") hits.permission_blocked++;
          if (got.quickOptions.length > 0) hits.recommended++;
          if (item.ask?.recommend === undefined) hits.no_recommend++;
        }

        const action = Math.floor(rand() * 10);
        if (action === 0) {
          const item = active[Math.floor(rand() * active.length)];
          if (specBatchable(item)) {
            if (specItemSelected(oracleSelected, item)) oracleSelected.delete(item.task_id);
            else {
              oracleSelected.set(item.task_id, {
                ask_id: item.ask_id,
                asked_at: item.asked_at,
              });
            }
          } else {
            hits.toggle_open_noop++;
          }
          selected = workspaceToggleSelection(selected, item.task_id, active);
          expect(selectionSnapshot(selected)).toEqual(selectionSnapshot(oracleSelected));
        } else if (action === 1) {
          const half = Math.ceil(active.length / 2);
          const group = (rand() < 0.5 ? active.slice(0, half) : active.slice(half)).map(
            (item) => item.task_id,
          );
          const selectableItems = group
            .map((id) => active.find((candidate) => candidate.task_id === id))
            .filter((item): item is WorkspacePendingDecision => item !== undefined && specBatchable(item));
          if (selectableItems.length !== group.length) hits.group_with_open++;
          const allSelected =
            selectableItems.length > 0 &&
            selectableItems.every((item) => specItemSelected(oracleSelected, item));
          for (const item of selectableItems) {
            if (allSelected) oracleSelected.delete(item.task_id);
            else {
              oracleSelected.set(item.task_id, {
                ask_id: item.ask_id,
                asked_at: item.asked_at,
              });
            }
          }
          selected = workspaceToggleSelectionMany(selected, group, active);
          expect(selectionSnapshot(selected)).toEqual(selectionSnapshot(oracleSelected));
        } else if (action === 2) {
          const allIds = active.map((item) => item.task_id);
          const selectableItems = active.filter(specBatchable);
          if (selectableItems.length !== allIds.length) hits.select_all_with_open++;
          const allSelected =
            selectableItems.length > 0 &&
            selectableItems.every((item) => specItemSelected(oracleSelected, item));
          for (const item of selectableItems) {
            if (allSelected) oracleSelected.delete(item.task_id);
            else {
              oracleSelected.set(item.task_id, {
                ask_id: item.ask_id,
                asked_at: item.asked_at,
              });
            }
          }
          selected = workspaceToggleSelectionMany(selected, allIds, active);
          expect(selectionSnapshot(selected)).toEqual(selectionSnapshot(oracleSelected));
        } else if (action === 3) {
          oracleSelected = new Map();
          selected = new Map();
        } else if (action === 4) {
          if (active.length > 4) {
            const selectedItems = active.filter((item) => specItemSelected(oracleSelected, item));
            const pool = selectedItems.length > 0 ? selectedItems : active;
            const removed = pool[Math.floor(rand() * pool.length)];
            active = active.filter((item) => item.task_id !== removed.task_id);
            const had = oracleSelected.delete(removed.task_id);
            oracleSelected = specPruneSelection(oracleSelected, active);
            const beforeSize = selected.size;
            selected = workspacePruneSelection(selected, active);
            if (had && beforeSize > selected.size) hits.prune_removed++;
            expect(selectionSnapshot(selected)).toEqual(selectionSnapshot(oracleSelected));
          }
        } else if (action === 5) {
          const selectedItems = workspaceSelectedItems(selected, active);
          const answers = workspaceBatchAnswers(selectedItems, { option: "Wait" });
          expect(answers.length).toBe(selectedItems.length);
          answers.forEach((answer, index) => {
            const source = selectedItems[index];
            expect(answer.task_id).toBe(source.task_id);
            expect(answer.expected_ask_id).toBe(source.ask_id);
            expect(answer.expected_asked_at).toBe(source.asked_at);
            expect(specBatchable(source)).toBe(true);
            expect(selected.get(source.task_id)).toEqual({
              ask_id: source.ask_id,
              asked_at: source.asked_at,
            });
          });
          hits.submit_checked++;
        } else if (action === 6) {
          const hadSelection = oracleSelected.size > 0;
          const target = pickTarget();
          const nextRisk = hadSelection ? "open" : specRisk(target) === "safe" ? "open" : "safe";
          active = active.map((item) =>
            item.task_id === target.task_id
              ? { ...item, ask: { ...item.ask, risk: nextRisk } }
              : item,
          );
          refreshPrune("risk");
        } else if (action === 7) {
          const target = pickTarget();
          roundCounter += 1;
          active = active.map((item) =>
            item.task_id === target.task_id
              ? { ...item, ask_id: `ask-${target.task_id}-round-${roundCounter}` }
              : item,
          );
          refreshPrune("ask_id");
        } else if (action === 8) {
          const target = pickTarget();
          roundCounter += 1;
          const nextAskedAt = new Date(baseTime + roundCounter * 1000).toISOString();
          active = active.map((item) =>
            item.task_id === target.task_id
              ? { ...item, asked_at: nextAskedAt, ask: { ...item.ask, asked_at: nextAskedAt } }
              : item,
          );
          refreshPrune("asked_at");
        } else {
          const target = pickTarget();
          const labels = target.ask?.options?.map((option) => option.label) ?? [];
          const nextRecommend = labels.length > 0 ? labels[step % labels.length] : undefined;
          active = active.map((item) =>
            item.task_id === target.task_id
              ? { ...item, ask: { ...item.ask, recommend: nextRecommend } }
              : item,
          );
          refreshPrune("benign");
        }

        for (const [id, fence] of selected) {
          const item = active.find((candidate) => candidate.task_id === id);
          expect(item).toBeDefined();
          expect(specBatchable(item!)).toBe(true);
          expect(item!.ask_id).toBe(fence.ask_id);
          expect(item!.asked_at).toBe(fence.asked_at);
        }
        for (const item of active) {
          expect(workspaceItemSelected(selected, item)).toBe(specItemSelected(oracleSelected, item));
        }
        const selectedItems = workspaceSelectedItems(selected, active);
        expect(selectedItems.map((item) => item.task_id)).toEqual(
          active
            .filter((item) => specItemSelected(oracleSelected, item))
            .map((item) => item.task_id),
        );
        expect(workspaceSharedBatchOptions(selectedItems)).toEqual(specSharedOptions(selectedItems));
        expect(workspaceSelectableTaskIds(active)).toEqual(
          active.filter(specBatchable).map((item) => item.task_id),
        );
      }
    }

    for (const [branch, count] of Object.entries(hits)) {
      expect(count, branch).toBeGreaterThan(0);
    }
  });
});

function eligibilityViolations(
  items: readonly WorkspacePendingDecision[],
  policy: WorkspaceBatchPolicy,
): string[] {
  const violations: string[] = [];
  for (const item of items) {
    const got = workspaceBatchEligibility(item, policy);
    if (got.risk !== specRisk(item)) violations.push(`risk:${item.task_id}`);
    if (got.batchable !== specBatchable(item)) violations.push(`batchable:${item.task_id}`);
    if (
      got.quickOptions.map((option) => option.label).join("|") !==
      specQuickLabels(item).join("|")
    ) {
      violations.push(`quick:${item.task_id}`);
    }
  }
  return violations;
}

function selectionViolations(
  items: readonly WorkspacePendingDecision[],
  policy: WorkspaceBatchPolicy,
): string[] {
  const allIds = items.map((item) => item.task_id);
  const selected = workspaceToggleSelectionMany(new Map(), allIds, items, policy);
  const violations: string[] = [];
  for (const item of items) {
    if (selected.has(item.task_id) !== specBatchable(item)) {
      violations.push(`selected:${item.task_id}`);
    }
  }
  return violations;
}

function selectionFenceViolations(
  items: readonly WorkspacePendingDecision[],
  selection: ReadonlyMap<string, WorkspaceBatchSelectionFence>,
  policy: WorkspaceBatchPolicy,
): string[] {
  const actual = workspacePruneSelection(selection, items, policy);
  const expected = specPruneSelection(selection, items);
  const violations: string[] = [];
  for (const [id, fence] of actual) {
    const exp = expected.get(id);
    if (!exp || exp.ask_id !== fence.ask_id || exp.asked_at !== fence.asked_at) {
      violations.push(`selection:${id}`);
    }
  }
  for (const id of expected.keys()) {
    if (!actual.has(id)) violations.push(`missing_selection:${id}`);
  }
  return violations;
}

describe("mutation anti-vacuity through the production policy path", () => {
  it("catches a policy that treats a missing or unknown risk as safe", () => {
    const items = [
      makeItem("missing", { recommend: "Wait", options: [opt("Wait")] }),
      makeItem("unknown", { risk: "pending", recommend: "Wait", options: [opt("Wait")] }),
    ];
    expect(eligibilityViolations(items, defaultWorkspaceBatchPolicy)).toEqual([]);
    const mutant: WorkspaceBatchPolicy = {
      ...defaultWorkspaceBatchPolicy,
      classifyRisk: (ask) => (ask?.risk === "open" ? "open" : "safe"),
    };
    const violations = eligibilityViolations(items, mutant);
    expect(violations).toContain("batchable:missing");
    expect(violations).toContain("batchable:unknown");
  });

  it("catches a policy whose group selection includes open items", () => {
    const items = [
      makeItem("safe", { risk: "safe", recommend: "Wait", options: [opt("Wait")] }),
      makeItem("open", { risk: "open", recommend: "Wait", options: [opt("Wait")] }),
    ];
    expect(selectionViolations(items, defaultWorkspaceBatchPolicy)).toEqual([]);
    const mutant: WorkspaceBatchPolicy = {
      ...defaultWorkspaceBatchPolicy,
      isGroupSelectable: () => true,
    };
    expect(selectionViolations(items, mutant)).toContain("selected:open");
  });

  it("catches a policy whose quick batch action picks the first option instead of the recommendation", () => {
    const items = [
      makeItem("quick", {
        risk: "safe",
        recommend: "Wait",
        options: [opt("Ship now"), opt("Wait")],
      }),
    ];
    expect(eligibilityViolations(items, defaultWorkspaceBatchPolicy)).toEqual([]);
    const mutant: WorkspaceBatchPolicy = {
      ...defaultWorkspaceBatchPolicy,
      isRecommendedOption: (ask, option) => (ask.options ?? [])[0]?.label === option.label,
    };
    expect(eligibilityViolations(items, mutant)).toContain("quick:quick");
  });

  it("catches a policy that ignores ask_id when validating a selection fence", () => {
    const before = makeItem("round", {
      risk: "safe",
      recommend: "Wait",
      options: [opt("Wait")],
    });
    const after = { ...before, ask_id: "ask-round-2" };
    const selected = workspaceToggleSelection(new Map(), "round", [before]);
    expect(selectionKeys(selected)).toEqual(["round"]);
    expect(selectionFenceViolations([after], selected, defaultWorkspaceBatchPolicy)).toEqual([]);

    const mutant: WorkspaceBatchPolicy = {
      ...defaultWorkspaceBatchPolicy,
      selectionFenceMatches: (item, fence) => fence.asked_at === item.asked_at,
    };
    expect(selectionFenceViolations([after], selected, mutant)).toContain("selection:round");
  });

  it("catches a policy that ignores asked_at when validating a selection fence", () => {
    const before = makeItem("clock", {
      risk: "safe",
      recommend: "Wait",
      options: [opt("Wait")],
    });
    const after = { ...before, asked_at: "2026-12-01T11:00:00Z" };
    const selected = workspaceToggleSelection(new Map(), "clock", [before]);
    expect(selectionFenceViolations([after], selected, defaultWorkspaceBatchPolicy)).toEqual([]);

    const mutant: WorkspaceBatchPolicy = {
      ...defaultWorkspaceBatchPolicy,
      selectionFenceMatches: (item, fence) => fence.ask_id === item.ask_id,
    };
    expect(selectionFenceViolations([after], selected, mutant)).toContain("selection:clock");
  });
});
