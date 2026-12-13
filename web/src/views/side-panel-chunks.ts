import { lazyPage } from "../lib/lazy-page";

// The shell and its contents can load together before the first side question.
export const SidePanel = lazyPage(() => import("./SidePanel").then((m) => m.SidePanel));
export const SidesPanel = lazyPage(() => import("./chat/SideQuestionPanel").then((m) => m.SidesPanel));
