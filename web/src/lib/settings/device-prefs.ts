import { languagePreference, setLanguagePreference } from "../../i18n";
import { devicePrefCallID, parseDevicePrefKey, type DevicePrefKey, type DevicePrefReceipt, type DevicePrefResult, type DevicePrefValue } from "./device-prefs-wire";
import { readSettingsScrollMode, writeSettingsScrollMode } from "./scroll-mode";

export const DEVICE_PREFS_FEATURE = "device_prefs_v1";

type ThemeChoice = Extract<DevicePrefValue, "system" | "light" | "dark">;
type TextSizeChoice = Extract<DevicePrefValue, "small" | "standard" | "large">;

interface LocalSetting<T extends DevicePrefValue> {
  read: () => string;
  write: (value: T) => void;
}

interface DevicePrefSetters {
  theme: LocalSetting<ThemeChoice>;
  textSize: LocalSetting<TextSizeChoice>;
  followLanguage: () => void;
}

function record(raw: unknown): raw is Record<string, unknown> {
  return raw !== null && typeof raw === "object" && !Array.isArray(raw);
}

function preference<T extends DevicePrefValue>(values: readonly T[], defaultValue: T, setting: LocalSetting<T>) {
  const accepts = (value: unknown): value is T => values.some((allowed) => allowed === value);
  const read = () => {
    const value = setting.read();
    return accepts(value) ? value : undefined;
  };
  return (change: unknown): DevicePrefResult => {
    const before = read();
    if (before === undefined) return { status: "unconfirmed" };
    if (change === undefined) return { status: "ok", value: before, default: defaultValue };
    if (!record(change) || !accepts(change.before) || !accepts(change.after)) return { status: "invalid" };
    if (before !== change.before) return { status: "conflict" };
    setting.write(change.after);
    const value = read();
    if (value !== change.after) return { status: "unconfirmed" };
    return { status: "ok", value };
  };
}

/** Handles a request from this page's authenticated hub socket, with one local writer and one read-back receipt. */
export function devicePrefReceiver(setters: DevicePrefSetters, send: (receipt: DevicePrefReceipt) => void) {
  let followLanguage = false;
  const gesture = (): DevicePrefResult => ({ status: "user_gesture_required" });
  const execute = {
    "device.theme": preference(["system", "light", "dark"], "system", setters.theme),
    "device.text_size": preference(["small", "standard", "large"], "standard", setters.textSize),
    "device.language": preference(["system", "en", "zh-Hans", "ja"], "system", {
      read: languagePreference,
      write: (value) => setLanguagePreference(value, () => { followLanguage = true; }),
    }),
    "device.settings_scroll_mode": preference(["on", "off"], "off", {
      read: () => readSettingsScrollMode() ? "on" : "off",
      write: (value) => { writeSettingsScrollMode(value === "on"); },
    }),
    "device.pwa_install": gesture,
    "device.notification_permission": gesture,
  } satisfies Record<DevicePrefKey, (change: unknown) => DevicePrefResult>;

  return (msg: unknown) => {
    if (!record(msg) || msg.type !== "device_pref_request" || typeof msg.call_id !== "string" || !/^[a-f0-9]{24}$/.test(msg.call_id)) return;
    const query = msg.query;
    const key = parseDevicePrefKey(record(query) && typeof query.key === "string" ? query.key : "");
    let result: DevicePrefResult = { status: "invalid" };
    followLanguage = false;
    if (typeof key === "string" && record(query)) {
      try {
        result = execute[key](query.change);
      } catch {
        result = { status: "unconfirmed" };
      }
    }
    send({ type: "device_pref_receipt", call_id: devicePrefCallID(msg.call_id), result });
    // A language change can reload the tab. Queue the receipt first.
    if (followLanguage && result.status === "ok") setters.followLanguage();
  };
}
