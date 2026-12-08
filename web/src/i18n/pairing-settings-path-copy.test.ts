import { describe, expect, it } from "vitest";
import en from "./locales/en/login.json";
import ja from "./locales/ja/login.json";
import zhHans from "./locales/zh-Hans/login.json";

// UX review D1: the sign-in help and the QR hint must name the SAME current per-platform Settings paths in every
// language. After the Settings › Advanced restructure, web and Android nest Devices under Advanced; Apple is
// Advanced › Devices & Pairing › Devices. The old copy mixed "Settings › Devices" with the Advanced paths and omitted
// Android from the English help.
describe("Pairing and browser sign-in settings path copy", () => {
  it("names the current web Devices path in en, zh-Hans, and ja", () => {
    expect(en.path_web_devices).toBe("Settings › Advanced › Devices");
    expect(zhHans.path_web_devices).toBe("设置 › 高级 › 设备");
    expect(ja.path_web_devices).toBe("設定 › 詳細 › デバイス");
    expect(en.credential_note).toContain(en.path_web_devices);
    expect(zhHans.credential_note).toContain(zhHans.path_web_devices);
    expect(ja.credential_note).toContain(ja.path_web_devices);
  });

  it("names the current Apple path with the platform's own Advanced wording", () => {
    expect(en.path_apple_devices).toBe("Settings › Advanced › Devices & Pairing › Devices");
    expect(zhHans.path_apple_devices).toBe("设置 › 高级 › 设备与配对 › 设备");
    expect(ja.path_apple_devices).toBe("設定 › 詳細設定 › デバイスとペアリング › デバイス");
  });

  it("names the current Android path under Advanced in every language", () => {
    expect(en.path_android_devices).toBe("Settings › Advanced › Devices");
    expect(zhHans.path_android_devices).toBe("设置 › 高级 › 设备");
    expect(ja.path_android_devices).toBe("設定 › 詳細 › デバイス");
  });

  it("keeps the QR hint as a template that shares the Apple and Android path keys", () => {
    for (const cat of [en, zhHans, ja]) {
      expect(cat.qr_hint).toContain("{apple}");
      expect(cat.qr_hint).toContain("{android}");
      // the old inconsistent shorthand is gone from the help copy
      expect(cat.help_step1).not.toContain("Advanced › Devices");
    }
  });

  it("gives the link errors distinct, actionable copy in every language", () => {
    for (const cat of [en, zhHans, ja]) {
      expect(cat.err_link_format).toContain("https://");
      expect(cat.err_link_not_persona).not.toBe(cat.invalid_link);
      expect(cat.invalid_link.length).toBeGreaterThan(20);
    }
  });
});
