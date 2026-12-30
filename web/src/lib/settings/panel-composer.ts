import { browserFlag } from "../browser-flag";

const keepOpen = browserFlag("persona.keep-panel-composer-open");
export const keepPanelComposerOpen = keepOpen.get;
export const setKeepPanelComposerOpen = keepOpen.set;
export const useKeepPanelComposerOpen = keepOpen.use;
