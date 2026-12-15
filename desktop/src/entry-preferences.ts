import type { JSONStore } from "./store.js";

// Each shortcut has its own opt-in on this computer. Core window, tray, update and in-progress
// controls never pass through this list. The island keeps its original switch in Notifications.
const SHORTCUTS = {
  trayCall: { title: "tray_call", hint: "shortcut_call_help", surface: "tray" },
  trayMeeting: { title: "tray_start_meeting", hint: "shortcut_meeting_help", surface: "tray" },
  locateInSidebar: { title: "view_locate_in_sidebar", hint: "shortcut_locate_help", surface: "view" },
  fileMenu: { title: "shortcut_files", hint: "shortcut_files_help", surface: "file" },
} as const;

type Shortcut = keyof typeof SHORTCUTS;
export type ShortcutSurface = typeof SHORTCUTS[Shortcut]["surface"];
type DesktopEntry = Shortcut | "island";
export type SavedEntries = Partial<Record<DesktopEntry, unknown>>;

export class EntryPreferences {
  private readonly choices: Partial<Record<DesktopEntry, boolean>> = {};
  private readonly shortcuts;

  constructor(private readonly platform: NodeJS.Platform, private readonly store: Pick<JSONStore, "update">, saved?: SavedEntries) {
    const mac = platform === "darwin";
    const keys = Object.keys(SHORTCUTS) as Shortcut[];
    this.shortcuts = keys.filter(key => mac || SHORTCUTS[key].surface === "tray");
    for (const key of this.shortcuts) this.choices[key] = saved?.[key] === true;
    this.choices.island = mac && saved?.island === true;
  }

  enabled(key: DesktopEntry): boolean {
    return this.choices[key] === true;
  }

  settings() {
    return this.shortcuts.map(key => ({ key, ...SHORTCUTS[key], enabled: this.enabled(key) }));
  }

  // Only registered shortcuts may be written from local Settings. Keep the previous choice on disk errors.
  async setShortcut(key: unknown, enabled: unknown): Promise<ShortcutSurface> {
    const item = this.shortcuts.find(id => id === key);
    if (!item || typeof enabled !== "boolean") throw new TypeError("Invalid desktop shortcut");
    await this.save(item, enabled);
    return SHORTCUTS[item].surface;
  }

  async setIsland(enabled: boolean): Promise<void> {
    await this.save("island", this.platform === "darwin" && enabled);
  }

  private async save(key: DesktopEntry, enabled: boolean): Promise<void> {
    await this.store.update({ [key]: enabled });
    this.choices[key] = enabled;
  }
}
