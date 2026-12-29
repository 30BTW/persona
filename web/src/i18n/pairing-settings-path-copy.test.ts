import { describe, expect, it } from "vitest";
import en from "./locales/en/login.json";
import ja from "./locales/ja/login.json";
import zhHans from "./locales/zh-Hans/login.json";

// The sign-in page keeps two distinct path families:
//  - the Help panel's copy-a-link flow uses `path_*_devices` (link creation still lives on each platform's
//    Devices page: Web, Apple, Android);
//  - the QR scan hint uses the unified `path_scan_signin` key: the one-tap "Scan to sign in on the web" row
//    at the top of Settings on iOS/iPadOS (#26595), Android, and HarmonyOS (#49144).
describe("Pairing and browser sign-in settings path copy", () => {
  it("names the current web Devices path in en, zh-Hans, and ja", () => {
    expect(en.path_web_devices).toBe("Settings › Devices");
    expect(zhHans.path_web_devices).toBe("设置 › 设备");
    expect(ja.path_web_devices).toBe("設定 › デバイス");
    expect(en.credential_note).toContain(en.path_web_devices);
    expect(zhHans.credential_note).toContain(zhHans.path_web_devices);
    expect(ja.credential_note).toContain(ja.path_web_devices);
  });

  it("keeps the Apple Devices path for the Help copy-a-link flow in every language", () => {
    expect(en.path_apple_devices).toBe("Settings › Devices & Persona Server › Devices & Pairing › Devices");
    expect(zhHans.path_apple_devices).toBe("设置 › 设备与 Persona 服务器 › 设备与配对 › 设备");
    expect(ja.path_apple_devices).toBe("設定 › デバイスと Persona サーバー › デバイスとペアリング › デバイス");
  });

  it("names the unified Settings-root scanner shortcut with the canonical row title in every language", () => {
    expect(en.path_scan_signin).toBe("Settings › Scan to sign in on the web");
    expect(zhHans.path_scan_signin).toBe("设置 › 扫码登录网页");
    expect(ja.path_scan_signin).toBe("設定 › Webログインをスキャン");
  });

  it("names the current Android path under Advanced in every language", () => {
    expect(en.path_android_devices).toBe("Settings › Advanced › Devices");
    expect(zhHans.path_android_devices).toBe("设置 › 高级 › 设备");
    expect(ja.path_android_devices).toBe("設定 › 詳細 › デバイス");
  });

  it("uses one unified QR hint path across mobile platforms in every language", () => {
    for (const cat of [en, zhHans, ja]) {
      expect(cat.qr_hint).toContain("{scan}");
      expect(cat.qr_hint).not.toContain("{apple}");
      expect(cat.qr_hint).not.toContain("{android}");
      expect(cat.qr_hint).not.toContain("Devices screen");
      expect(cat.qr_hint).not.toContain("「设备」页面");
      expect(cat.qr_hint).not.toContain("「デバイス」画面");
    }
    expect(en.qr_hint).not.toContain("Scan browser sign-in code");
    expect(zhHans.qr_hint).not.toContain("扫描网页登录码");
    expect(ja.qr_hint).not.toContain("ブラウザのログインコードを読み取る");
  });

  it("mentions the unified one-tap scanner path across iOS, Android, and HarmonyOS in help_scan", () => {
    expect(en.help_scan).toContain(en.path_scan_signin);
    expect(en.help_scan).toContain("HarmonyOS");
    expect(en.help_scan).not.toContain("Scan browser sign-in code");

    expect(zhHans.help_scan).toContain(zhHans.path_scan_signin);
    expect(zhHans.help_scan).toContain("鸿蒙");
    expect(zhHans.help_scan).not.toContain("扫描网页登录码");

    expect(ja.help_scan).toContain(ja.path_scan_signin);
    expect(ja.help_scan).toContain("HarmonyOS");
    expect(ja.help_scan).not.toContain("ブラウザのログインコードを読み取る");
  });

  it("gives the link errors distinct, actionable copy in every language", () => {
    for (const cat of [en, zhHans, ja]) {
      expect(cat.err_link_format).toContain("https://");
      expect(cat.err_link_not_persona).not.toBe(cat.invalid_link);
      expect(cat.invalid_link.length).toBeGreaterThan(20);
    }
  });
});
