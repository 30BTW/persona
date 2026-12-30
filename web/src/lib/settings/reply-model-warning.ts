import { browserFlag } from "../browser-flag";

const hideMismatch = browserFlag("persona.hide-reply-model-mismatch");
export const hideReplyModelMismatch = hideMismatch.get;
export const setHideReplyModelMismatch = hideMismatch.set;
export const useHideReplyModelMismatch = hideMismatch.use;
