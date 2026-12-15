import type { MenuItemConstructorOptions } from "electron";
import type { LiveMenuItem, TrayLiveAction } from "./live.js";
import type { UpdateAction, UpdateMenuItem } from "./update-state.js";

export interface TrayLabels {
  readonly open: string;
  readonly quit: string;
}

/** Open, then the calls and meetings section when there is one (live.ts, #21379), then the update section when there is
 *  one, then Quit. No Electron at run time, so the shape is unit-tested. */
export function trayTemplate(labels: TrayLabels, update: readonly UpdateMenuItem[], run: {
  readonly open: () => void;
  readonly quit: () => void;
  readonly update: (action: UpdateAction) => void;
  readonly live?: ((action: TrayLiveAction) => void) | undefined;
}, live: readonly LiveMenuItem[] = []): MenuItemConstructorOptions[] {
  // A status line has no action and is shown disabled, so it reads as text rather than as a dead button.
  const section = <A>(items: readonly { label: string; action?: A }[], act: ((action: A) => void) | undefined): MenuItemConstructorOptions[] =>
    items.map(item => {
      const action = item.action;
      return action !== undefined && act ? { label: item.label, click: () => act(action) } : { label: item.label, enabled: false };
    });
  const divided = (items: MenuItemConstructorOptions[]): MenuItemConstructorOptions[] => items.length > 0 ? [...items, { type: "separator" }] : [];
  return [
    { label: labels.open, click: run.open },
    { type: "separator" },
    ...divided(section(live, run.live)),
    ...divided(section(update, run.update)),
    { label: labels.quit, click: run.quit },
  ];
}
