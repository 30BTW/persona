let loading: Promise<unknown> | undefined;
let serifLoading: Promise<unknown> | undefined;

/** Register the shipped faces before a consumer measures text. The first screen loads this after paint. */
export function loadFontFaces() {
  return loading ??= import("./font-assets/faces.css").catch(() => { loading = undefined; });
}

/** Register deferred Source Serif 4 Latin variable faces strictly on demand (serif prose preset or verse blocks). */
export function loadSerifFontFaces() {
  return serifLoading ??= import("./font-assets/serif.css").catch(() => { serifLoading = undefined; });
}
