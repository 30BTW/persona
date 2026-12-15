import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import { uIPlacementRegionID, type UIPlacementVisibility } from "../../lib/ui-placements-wire";

export const COMPOSER_ACTIONS_REGION = uIPlacementRegionID("core/composer.actions" satisfies WebUIPlacementRegionID);

export const COMPOSER_ACTIONS_ENTRY_IDS = [
  "core/composer.open-attachments",
  "core/composer.model",
  "module/voice/dictation",
  "core/composer.context-meter",
  "core/composer.attach-local",
  "core/composer.attach-plan",
  "core/composer.reference-file",
  "core/composer.reference-session",
  "core/composer.reference-skill",
  "core/composer.permission-mode",
  "core/composer.follow-up-mode",
] as const satisfies readonly WebUIPlacementEntryID[];

export type ComposerActionEntryID = (typeof COMPOSER_ACTIONS_ENTRY_IDS)[number];

export type ComposerPlusMenuEntryID =
  | "core/composer.attach-local"
  | "core/composer.attach-plan"
  | "core/composer.reference-file"
  | "core/composer.reference-session"
  | "core/composer.reference-skill";

export const COMPOSER_ACTIONS_DEFAULTS: Readonly<Record<ComposerActionEntryID, UIPlacementVisibility>> = {
  "core/composer.open-attachments": "pinned",
  "core/composer.model": "pinned",
  "module/voice/dictation": "pinned",
  "core/composer.context-meter": "pinned",
  "core/composer.attach-local": "more",
  "core/composer.attach-plan": "more",
  "core/composer.reference-file": "more",
  "core/composer.reference-session": "more",
  "core/composer.reference-skill": "more",
  "core/composer.permission-mode": "pinned",
  "core/composer.follow-up-mode": "hidden",
};

export const composerActionsPlacementBinding = {
  region: "core/composer.actions" satisfies WebUIPlacementRegionID,
  entries: COMPOSER_ACTIONS_DEFAULTS,
} as const;
