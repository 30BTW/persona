// Lazy runtime projection for MachineDetail's opt-in work folder setting (Issue #51147).
// Kept in its own module so MachineDetail-only placement logic stays off the initial Web bundle path.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import type { UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";
import { DEVICES_WORK_DIR, projectDevicesActions } from "./devices-actions-placements";

// Declared for Core UI Governance static binding proof (scripts/ci/ui_governance/web_ast.mjs).
export const MACHINE_DETAIL_DEVICES_REGION = "core/devices.actions" satisfies WebUIPlacementRegionID;
export const MACHINE_DETAIL_WORK_DIR = "core/devices.work-dir" satisfies WebUIPlacementEntryID;

export const machineDetailPlacementBinding = {
  region: MACHINE_DETAIL_DEVICES_REGION,
  entries: {
    [MACHINE_DETAIL_WORK_DIR]: { defaultVisibility: "hidden" as UIPlacementVisibility },
  },
} as const;

export interface ProjectedMachineDetailWorkDir {
  showWorkDir: boolean;
}

export function projectMachineDetailWorkDir(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedMachineDetailWorkDir {
  if (!placements) return { showWorkDir: false };
  const projected = projectDevicesActions(placements, formFactor);
  const vis = new Map<string, UIPlacementVisibility>([
    [MACHINE_DETAIL_WORK_DIR, projected.visibility[DEVICES_WORK_DIR]],
  ]);
  return { showWorkDir: vis.get(MACHINE_DETAIL_WORK_DIR) !== "hidden" };
}
