// The picture tools of a chat: the image editor's (`ImageEditor.tsx`) and the image viewer's bar (`ImageViewer.tsx`).
import type { FixedPlacementBinding } from "../../lib/ui-placements-fixed";

export const attachmentPreviewToolsPlacementBinding = {
  region: "core/composer.attachment-preview-tools",
  entries: {
    "core/composer.attachment-annotate-box": { defaultVisibility: "hidden", shipped: "pinned" },
    "core/composer.attachment-annotate-pen": { defaultVisibility: "hidden", shipped: "pinned" },
    "core/composer.attachment-crop": { defaultVisibility: "hidden", shipped: "pinned" },
  },
} as const satisfies FixedPlacementBinding;

export const attachmentActionsPlacementBinding = {
  region: "core/message.attachment-actions",
  entries: {
    "core/message.attachment-edit": { defaultVisibility: "hidden", shipped: "pinned" },
    "core/message.attachment-download": { defaultVisibility: "hidden", shipped: "pinned" },
    "core/message.attachment-comment": { defaultVisibility: "hidden", shipped: "pinned" },
    "core/message.attachment-open-in-files": { defaultVisibility: "hidden", shipped: "pinned" },
  },
} as const satisfies FixedPlacementBinding;
