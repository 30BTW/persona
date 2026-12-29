// Search and the filters over the knowledge list (`KBList.tsx`).
import type { FixedPlacementBinding } from "../../lib/ui-placements-fixed";

export const knowledgeToolbarPlacementBinding = {
  region: "core/knowledge.toolbar",
  entries: {
    "core/knowledge.search": { defaultVisibility: "hidden", shipped: "pinned" },
    "core/knowledge.filter-kind": { defaultVisibility: "hidden", shipped: "pinned" },
  },
} as const satisfies FixedPlacementBinding;
