import { describe, expect, it } from "vitest";
import urlClassification from "../../../spec/fixtures/link-routing/url-classification.json";
import { classifyLinkURL, decideLinkRouting, defaultTargetSelection, isLoopbackLinkURL, type LinkRoutingContext } from "./link-routing-engine";
import {
  linkRoutingBrowserID,
  linkRoutingProfileID,
  linkRoutingRuleID,
  type LinkRoutingConfig,
  type LinkRoutingRule,
} from "./link-routing-wire";

const ctx: LinkRoutingContext = { surface: "message", sourceMachineId: "m1", sessionId: "s1" };

type RawRule = Omit<LinkRoutingRule, "id" | "source_machine_id" | "target_machine_id" | "session_id"> & {
  id?: string;
  source_machine_id?: string;
  target_machine_id?: string;
  session_id?: string;
};

function rule(over: RawRule & Pick<LinkRoutingRule, "action">): LinkRoutingRule {
  return { id: linkRoutingRuleID(`rule_${Math.random().toString(36).slice(2)}`), ...over } as LinkRoutingRule;
}

function config(rules: RawRule[] = [], defaultAction: LinkRoutingConfig["default_action"] = "open_local"): LinkRoutingConfig {
  return { version: 1, revision: 1, default_action: defaultAction, rules: rules as LinkRoutingRule[] };
}

describe("decideLinkRouting", () => {
  it("keeps the existing local behavior with no config or open_local default", () => {
    expect(decideLinkRouting("https://example.com/a", null, ctx)).toEqual({ kind: "local" });
    expect(decideLinkRouting("https://example.com/a", undefined, ctx)).toEqual({ kind: "local" });
    expect(decideLinkRouting("https://example.com/a", config(), ctx)).toEqual({ kind: "local" });
  });

  it("uses the global ask default when there is no matching rule", () => {
    expect(decideLinkRouting("https://example.com/a", config([], "ask"), ctx)).toEqual({ kind: "ask" });
  });

  it("matches an exact session before a source machine or host rule regardless of priority", () => {
    const sessionRule = rule({
      action: "open_machine",
      source_machine_id: "m1",
      session_id: "s1",
      target_machine_id: "remote-session",
      priority: 1,
    });
    const machineRule = rule({
      action: "open_machine",
      source_machine_id: "m1",
      target_machine_id: "remote-machine",
      priority: 100,
    });
    const hostRule = rule({
      action: "open_machine",
      host_pattern: "example\\.com",
      target_machine_id: "remote-host",
      priority: 100,
    });
    const decision = decideLinkRouting("https://example.com/a", config([hostRule, machineRule, sessionRule]), ctx);
    expect(decision).toMatchObject({ kind: "machine", targetMachineId: "remote-session" });
    expect(decision.rule?.id).toBe(sessionRule.id);
  });

  it("narrows session rules by both machine and session", () => {
    const sessionRule = rule({
      action: "open_machine",
      source_machine_id: "m1",
      session_id: "other",
      target_machine_id: "remote",
    });
    const machineRule = rule({ action: "open_local", source_machine_id: "m1" });
    const decision = decideLinkRouting("https://example.com/a", config([sessionRule, machineRule]), ctx);
    expect(decision).toMatchObject({ kind: "local", rule: machineRule });
  });

  it("ignores a session scope without source_machine_id", () => {
    const bad = rule({ action: "open_machine", session_id: "s1", target_machine_id: "remote" });
    const local = rule({ action: "open_local" });
    expect(decideLinkRouting("https://example.com/a", config([bad, local]), ctx)).toMatchObject({
      kind: "local",
      rule: local,
    });
  });

  it("matches source machine before host-only scope", () => {
    const host = rule({ action: "open_machine", host_pattern: "example\\.com", target_machine_id: "host" });
    const machine = rule({ action: "open_machine", source_machine_id: "m1", target_machine_id: "machine" });
    expect(decideLinkRouting("https://example.com/a", config([host, machine]), ctx)).toMatchObject({
      targetMachineId: "machine",
    });
  });

  it("matches host patterns case-insensitively and optional ports", () => {
    const host = rule({ action: "open_machine", host_pattern: "EXAMPLE\\.COM", target_machine_id: "h" });
    const port = rule({ action: "open_machine", host_pattern: "example\\.com", port: 8443, target_machine_id: "p" });
    expect(decideLinkRouting("https://Example.COM/a", config([host]), ctx).targetMachineId).toBe("h");
    expect(decideLinkRouting("https://example.com:8443/a", config([port, host]), ctx).targetMachineId).toBe("p");
    expect(decideLinkRouting("https://example.com/a", config([port]), ctx).kind).toBe("local");
  });

  it("uses default ports when the URL omits them", () => {
    const http = rule({ action: "open_machine", host_pattern: "example\\.com", port: 80, target_machine_id: "http" });
    const https = rule({ action: "open_machine", host_pattern: "example\\.com", port: 443, target_machine_id: "https" });
    expect(decideLinkRouting("http://example.com/", config([http]), ctx).targetMachineId).toBe("http");
    expect(decideLinkRouting("https://example.com/", config([https]), ctx).targetMachineId).toBe("https");
  });

  it("chooses higher priority within the same scope and keeps config order on ties", () => {
    const low = rule({ action: "open_machine", source_machine_id: "m1", target_machine_id: "low", priority: 1 });
    const high = rule({ action: "open_machine", source_machine_id: "m1", target_machine_id: "high", priority: 9 });
    const tiedFirst = rule({ action: "open_machine", host_pattern: "example\\.com", target_machine_id: "first", priority: 3 });
    const tiedSecond = rule({ action: "open_machine", host_pattern: "example\\.com", target_machine_id: "second", priority: 3 });
    expect(decideLinkRouting("https://example.com", config([low, high]), ctx).targetMachineId).toBe("high");
    expect(decideLinkRouting("https://example.com", config([tiedFirst, tiedSecond]), ctx).targetMachineId).toBe("first");
  });

  it("ignores invalid regex patterns and still applies a later valid rule", () => {
    const invalid = rule({ action: "open_machine", host_pattern: "[", target_machine_id: "bad" });
    const valid = rule({ action: "open_machine", host_pattern: "example\\.com", target_machine_id: "ok" });
    expect(decideLinkRouting("https://example.com", config([invalid, valid]), ctx).targetMachineId).toBe("ok");
  });

  it("never silently routes loopback hosts to a remote machine and falls through to default", () => {
    const remote = rule({
      action: "open_machine",
      host_pattern: "localhost",
      target_machine_id: "remote",
      allow_private_network: true,
    });
    const loopbackUrls = [
      "http://localhost:5173/",
      "http://127.0.0.1:5173/",
      "http://127.1.2.3:3000/",
      "http://[::1]:4173/",
    ];
    for (const url of loopbackUrls) {
      expect(decideLinkRouting(url, config([remote]), ctx)).toEqual({ kind: "local" });
      expect(decideLinkRouting(url, config([remote], "ask"), ctx)).toEqual({ kind: "ask" });
    }
  });

  it("degrades offline or unknown source machines to local behavior before rules", () => {
    const remote = rule({ action: "open_machine", target_machine_id: "remote" });
    const offline: LinkRoutingContext = { ...ctx, sourceOnline: false };
    const unknown: LinkRoutingContext = { ...ctx, sourceKnown: false };
    expect(decideLinkRouting("https://example.com", config([remote], "ask"), offline)).toEqual({ kind: "local" });
    expect(decideLinkRouting("https://example.com", config([remote], "ask"), unknown)).toEqual({ kind: "local" });
  });

  it("supports explicit ask and open_local rule actions", () => {
    const ask = rule({ action: "ask", host_pattern: "example\\.com" });
    const local = rule({ action: "open_local", source_machine_id: "m1" });
    expect(decideLinkRouting("https://example.com", config([ask]), ctx)).toMatchObject({ kind: "ask" });
    expect(decideLinkRouting("https://example.com", config([local]), ctx)).toMatchObject({
      kind: "local",
      rule: local,
    });
  });

  it("rejects machine rules without a target", () => {
    const broken = rule({ action: "open_machine" });
    expect(decideLinkRouting("https://example.com", config([broken]), ctx).kind).toBe("local");
  });

  it("does not treat Feishu or hub origins as external routing candidates", () => {
    const remote = rule({ action: "open_machine", target_machine_id: "remote" });
    expect(decideLinkRouting("https://example.feishu.cn/docx/x", config([remote]), ctx)).toEqual({ kind: "local" });
    expect(
      decideLinkRouting("https://hub.example/s/m1/s1", config([remote]), { ...ctx, hubOrigins: ["https://hub.example"] }),
    ).toEqual({ kind: "local" });
    expect(decideLinkRouting("mailto:someone@example.com", config([remote]), ctx)).toEqual({ kind: "local" });
  });

  it("passes browser/profile and private-network fields through a machine decision", () => {
    const r = rule({
      action: "open_machine",
      target_machine_id: "remote",
      browser_id: linkRoutingBrowserID("chrome"),
      profile_id: linkRoutingProfileID("work"),
      allow_private_network: true,
    });
    expect(decideLinkRouting("https://example.com", config([r]), ctx)).toEqual({
      kind: "machine",
      rule: r,
      targetMachineId: "remote",
      browserId: "chrome",
      profileId: "work",
      allowPrivateNetwork: true,
    });
  });
});

describe("classifyLinkURL", () => {
  it("replays the shared Go/Web URL classification fixture", () => {
    expect(urlClassification.version).toBe(1);
    expect(urlClassification.cases.length).toBeGreaterThan(0);
    const allowed = new Set(["public", "private", "metadata", "invalid"]);
    const seen = new Set<string>();
    for (const c of urlClassification.cases) {
      expect(seen.has(c.name), `duplicate case ${c.name}`).toBe(false);
      seen.add(c.name);
      expect(allowed.has(c.expected), c.name).toBe(true);
      expect(classifyLinkURL(c.url), `${c.name} (${c.url})`).toBe(c.expected);
    }
  });

  it("classifies public and private literals", () => {
    expect(classifyLinkURL("https://example.com/a")).toBe("public");
    expect(classifyLinkURL("http://8.8.8.8/")).toBe("public");
    for (const url of [
      "http://127.0.0.1:3000/",
      "http://localhost:3000/",
      "http://10.0.0.1/",
      "http://172.16.4.4/",
      "http://172.31.255.255/",
      "http://192.168.1.1/",
      "http://169.254.10.10/",
      "http://100.64.0.1/",
      "http://100.127.255.255/",
      "http://[::1]/",
      "http://[fe80::1]/",
      "http://[fd00::1]/",
      "http://[::ffff:10.0.0.1]/",
    ]) {
      expect(classifyLinkURL(url), url).toBe("private");
    }
  });

  it("hard-classifies cloud metadata addresses and hostnames", () => {
    for (const url of [
      "http://169.254.169.254/latest/meta-data/",
      "http://169.254.0.23/latest/meta-data/", // Tencent
      "http://169.254.42.42/latest/meta-data/", // Scaleway
      "http://100.100.100.200/latest/meta-data/", // Alibaba
      "http://metadata.tencentyun.com/",
      "http://metadata.google.internal/",
      "http://[fd00:ec2::254]/",
    ]) {
      expect(classifyLinkURL(url), url).toBe("metadata");
    }
  });

  it("normalizes Unicode dot separators and full-width letters like the URL parser", () => {
    for (const url of [
      "http://169。254。169。254/",
      "http://169．254．169．254/",
      "http://169｡254｡169｡254/",
      "http://169。254。0。23/",
      "http://metadata。google。internal/",
      "http://ｍｅｔａｄａｔａ。google。internal/",
    ]) {
      expect(classifyLinkURL(url), url).toBe("metadata");
    }
    expect(classifyLinkURL("http://10。0。0。5/")).toBe("private");
    expect(classifyLinkURL("http://face.cafe/")).toBe("public");
    expect(classifyLinkURL("http://dead.beef/")).toBe("public");
    expect(classifyLinkURL("http://0x7f.0.0.1/")).toBe("invalid");
    // Trailing fullwidth dot is trimmed like ASCII: metadata still classifies metadata, while a trailing-dot IP
    // literal stays non-canonical and invalid.
    expect(classifyLinkURL("http://metadata.google.internal。/")).toBe("metadata");
    expect(classifyLinkURL("http://169.254.169.254。/")).toBe("invalid");
  });

  it("bounds URL length by UTF-8 bytes like the server", () => {
    const prefix = "https://example.com/";
    const exact = prefix + "\u00e9".repeat((8192 - prefix.length) / 2);
    expect(exact.length).toBeLessThan(8192);
    expect(classifyLinkURL(exact)).toBe("public");
    expect(classifyLinkURL(`${exact}\u00e9`)).toBe("invalid");
  });

  it("rejects non-canonical IP literals and IPv6 zone ids", () => {
    for (const url of [
      "http://2130706433/",
      "http://0177.0.0.1/",
      "http://0x7f000001/",
      "http://0x7f.0.0.1/",
      "http://127.1/",
      "http://127.0.0.1./",
      "http://169.254.169.254./",
      "http://[fe80::1%eth0]/",
      "http://[fe80::1%25eth0]/",
      "file:///etc/passwd",
    ]) {
      expect(classifyLinkURL(url), url).toBe("invalid");
    }
  });
});

describe("loopback normalization and pattern subset", () => {
  it("treats *.localhost as loopback", () => {
    expect(classifyLinkURL("http://foo.localhost:3000/")).toBe("private");
    expect(isLoopbackLinkURL("http://bar.localhost/")).toBe(true);
    expect(isLoopbackLinkURL("http://localhost./")).toBe(true);
  });

  it("ignores RE2-only patterns the browser cannot evaluate identically", () => {
    const rule = {
      id: linkRoutingRuleID("rule_re2"),
      action: "ask" as const,
      host_pattern: "example\\z",
    } as LinkRoutingRule;
    expect(decideLinkRouting("http://examplez.com/", config([rule]), ctx).kind).toBe("local");
  });

  it("falls back to the first online machine when browser discovery is empty", () => {
    expect(defaultTargetSelection([{ id: "m1" }, { id: "m2" }], [["m1", []], ["m2", []]])).toBe("m1::");
    expect(
      defaultTargetSelection(
        [{ id: "m1" }],
        [["m1", [{ id: "chrome", profiles: [{ id: "p1" }] }]]],
      ),
    ).toBe("m1::chrome::p1");
  });
});

describe("unsupported regex character classes", () => {
  const unsupported = [
    "\\p{L}",
    "\\P{L}",
    "\\pL",
    "[[:alpha:]]",
    "[a-z[:^digit:]]",
  ];
  it("ignores each construct rather than matching with different semantics", () => {
    for (const pattern of unsupported) {
      const rule = {
        id: linkRoutingRuleID("rule_class"),
        action: "ask" as const,
        host_pattern: pattern,
      } as LinkRoutingRule;
      expect(decideLinkRouting("http://example.com/", config([rule]), ctx).kind, pattern).toBe("local");
    }
  });
});
