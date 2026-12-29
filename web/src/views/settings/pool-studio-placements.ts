// The execution-pools module in Settings › Models (`PoolsStudioView.tsx`, `TopologyZonesCard.tsx`).
import type { FixedPlacementBinding } from "../../lib/ui-placements-fixed";

export const poolStudioPlacementBinding = {
  region: "core/execution.pool-studio-actions",
  entries: {
    "core/execution.pool-usage": { defaultVisibility: "hidden", shipped: "pinned" },
    "core/execution.pool-definitions": { defaultVisibility: "hidden", shipped: "pinned" },
    "core/execution.topology-zones": { defaultVisibility: "hidden", shipped: "pinned" },
  },
} as const satisfies FixedPlacementBinding;
