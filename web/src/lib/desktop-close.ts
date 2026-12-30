// Coordinates macOS desktop Cmd+W close requests so an open right-hand pane (or split pane) closes before the window.
// Mounted surfaces register handlers with explicit priority; higher priority runs first (LIFO on equal priority).

export type DesktopCloseHandler = () => boolean;

interface CloseRegistration {
  readonly priority: number;
  readonly handler: DesktopCloseHandler;
}

const registrations: CloseRegistration[] = [];

export function registerDesktopCloseHandler(handler: DesktopCloseHandler, priority = 0): () => void {
  const entry: CloseRegistration = { priority, handler };
  registrations.push(entry);
  return () => {
    const index = registrations.indexOf(entry);
    if (index !== -1) registrations.splice(index, 1);
  };
}

/** Runs registered close handlers from highest priority (most recent first on ties) until one handles the request. */
export function handleDesktopCloseRequest(): boolean {
  const ordered = registrations
    .map((entry, index) => ({ entry, index }))
    .sort((a, b) => b.entry.priority - a.entry.priority || b.index - a.index);
  for (const { entry } of ordered) {
    if (entry.handler()) return true;
  }
  return false;
}
