import type { RootOverlay } from "./shell/root-overlays";
import { lazyPage } from "../lib/lazy-page";

// The shell and its contents can load together before the first side question.
export const SidePanel: RootOverlay<"core/shell.side-panel"> = lazyPage(() => import("./SidePanel").then((m) => m.SidePanel));
export const SidesPanel = lazyPage(() => import("./chat/SideQuestionPanel").then((m) => m.SidesPanel));
