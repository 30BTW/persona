// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import type { ErrorEvent } from "@sentry/react";
import { pathPattern, scrubText } from "../error-reports";
import { regionOf, testidOp } from "../rum/names";
import { frameFile, scrubBreadcrumb, scrubEvent, scrubSpan, urlTemplate, type Scrubbers, type StreamedSpan } from "./scrub";

const s: Scrubbers = {
  pathPattern,
  scrubText,
  page: (url) => (url.includes("/sessions/") ? "session.chat" : "assistant"),
  control: (el) => testidOp(el) ?? regionOf(el),
  origin: "https://hub.example.com",
  base: "",
};

const span = (name: string, attributes: Record<string, unknown>): StreamedSpan =>
  ({ trace_id: "a".repeat(32), span_id: "b".repeat(16), name, start_timestamp: 1, status: "ok", is_segment: false, attributes }) as StreamedSpan;

describe("urlTemplate", () => {
  it("keeps the API as its pattern, the app's scripts by path, and nothing of another origin", () => {
    expect(urlTemplate("https://hub.example.com/api/v1/sessions/mac-1/abc123/messages?draft=hello#x", s)).toBe("/api/v1/sessions/:id/:id/messages");
    expect(urlTemplate("/api/v1/inbox", s)).toBe("/api/v1/inbox");
    expect(urlTemplate("https://hub.example.com/assets/App-P3jYeJwi.js", s)).toBe("/assets/App-P3jYeJwi.js");
    expect(urlTemplate("https://other.example.org/u/alice?token=1", s)).toBe("other");
    expect(urlTemplate("https://hub.example.com/sessions/mac-1/abc123", s)).toBe("/sessions/:id/:id");
    expect(urlTemplate("/prefix/api/v1/kb/notes/plan.md", { ...s, base: "/prefix" })).toBe("/api/v1/kb/:id/:id");
  });

  it("names a frame's file by the app's script path, anything else other", () => {
    expect(frameFile("https://hub.example.com/assets/client-Ab12Cd34.js", s)).toBe("app:///assets/client-Ab12Cd34.js");
    expect(frameFile("chrome-extension://abcdef/content.js", s)).toBe("other");
    expect(frameFile("<anonymous>", s)).toBe("other");
  });
});

describe("scrubBreadcrumb", () => {
  it("names a click by its control, never its selector or text", () => {
    document.body.innerHTML = '<main><button data-testid="composer-send" title="Send to Alice">Send</button></main>';
    const button = document.querySelector("button")!;
    const out = scrubBreadcrumb({ category: "ui.click", message: 'main > button[title="Send to Alice"]' }, { event: { target: button } }, s);
    expect(out).toEqual({ category: "ui.click", message: "chat.send", type: undefined, level: undefined, timestamp: undefined });
    document.body.innerHTML = '<aside><span id="contact-bob">Bob</span></aside>';
    expect(scrubBreadcrumb({ category: "ui.click", message: "aside > span#contact-bob" }, { event: { target: document.querySelector("span") } }, s)?.message).toBe("panel");
  });

  it("keeps a request's method, pattern and status, and drops the page's own reports and console output", () => {
    const out = scrubBreadcrumb({ category: "fetch", data: { method: "post", url: "/api/v1/sessions/m/s/messages?x=1", status_code: 202, request_body_size: 10 } }, undefined, s);
    expect(out?.data).toEqual({ method: "POST", url: "/api/v1/sessions/:id/:id/messages", status_code: 202 });
    expect(scrubBreadcrumb({ category: "fetch", data: { url: "/api/v1/telemetry/envelope" } }, undefined, s)).toBeNull();
    expect(scrubBreadcrumb({ category: "xhr", data: { url: "https://hub.example.com/api/v1/error-reports" } }, undefined, s)).toBeNull();
    expect(scrubBreadcrumb({ category: "console", message: "token=secret" }, undefined, s)).toBeNull();
  });

  it("names navigations by page type and scrubs any other message", () => {
    expect(scrubBreadcrumb({ category: "navigation", data: { from: "/", to: "/sessions/m/s" } }, undefined, s)?.data).toEqual({ from: "assistant", to: "session.chat" });
    expect(scrubBreadcrumb({ category: "custom", message: "mail me@example.com at https://hub.example.com/x?y=1" }, undefined, s)?.message).toBe("mail <email> at /x");
  });
});

describe("scrubEvent", () => {
  it("leaves no user, request detail, extra data, context lines or foreign file", () => {
    const event = {
      type: undefined,
      message: "failed for me@example.com",
      user: { id: "u1", ip_address: "{{auto}}" },
      server_name: "laptop",
      extra: { draft: "hello" },
      request: { url: "https://hub.example.com/sessions/m/s?draft=hi", headers: { "User-Agent": "UA" } },
      exception: {
        values: [{
          type: "TypeError",
          value: "cannot read https://hub.example.com/api/v1/kb/notes?q=secret",
          stacktrace: { frames: [
            { filename: "https://hub.example.com/assets/App-P3jYeJwi.js", abs_path: "https://hub.example.com/assets/App-P3jYeJwi.js", lineno: 1, colno: 2, context_line: "const secret = 1", vars: { a: 1 } },
            { filename: "chrome-extension://x/y.js", lineno: 3 },
          ] },
        }],
      },
      contexts: { trace: { trace_id: "a".repeat(32), span_id: "b".repeat(16) }, culture: { timezone: "Asia/Shanghai" }, react: { componentStack: "at Composer (https://hub.example.com/assets/App-P3jYeJwi.js:1:2)" } },
    } as unknown as ErrorEvent;
    const out = scrubEvent(event, s);
    expect(out.user).toBeUndefined();
    expect(out.server_name).toBeUndefined();
    expect(out.extra).toBeUndefined();
    expect(out.request).toEqual({ url: "/sessions/:id/:id" });
    expect(out.message).toBe("failed for <email>");
    const ex = out.exception!.values![0]!;
    expect(ex.value).toBe("cannot read /api/v1/kb/notes");
    expect(ex.stacktrace!.frames![0]).toEqual({ filename: "app:///assets/App-P3jYeJwi.js", abs_path: "app:///assets/App-P3jYeJwi.js", lineno: 1, colno: 2 });
    expect(ex.stacktrace!.frames![1]!.filename).toBe("other");
    expect(Object.keys(out.contexts!).sort()).toEqual(["react", "trace"]);
    expect((out.contexts!.react as { componentStack: string }).componentStack).toBe("at Composer (/assets/App-P3jYeJwi.js:1:2)");
  });
});

describe("scrubSpan", () => {
  it("names a request by its method and pattern, and drops who and where", () => {
    const out = scrubSpan(span("GET https://hub.example.com/api/v1/sessions/m/s/items?after=9", {
      "sentry.op": "http.client",
      "http.request.method": "GET",
      "url.full": "https://hub.example.com/api/v1/sessions/m/s/items?after=9",
      "url.query": "after=9",
      "server.address": "hub.example.com",
      "http.response.status_code": 200,
      "user_agent.original": "UA",
    }), s);
    expect(out.name).toBe("GET /api/v1/sessions/:id/:id/items");
    expect(out.attributes).toEqual({ "sentry.op": "http.client", "http.request.method": "GET", "url.full": "/api/v1/sessions/:id/:id/items", "http.response.status_code": 200 });
  });

  it("never names an interaction by its element, and keeps a page's type", () => {
    expect(scrubSpan(span('body > div > button[title="Reply to Alice"]', { "sentry.op": "ui.interaction.click" }), s).name).toBe("ui.interaction.click");
    expect(scrubSpan(span("session.chat", { "sentry.op": "navigation" }), s).name).toBe("session.chat");
    expect(scrubSpan(span("/sessions/m/s", { "sentry.op": "pageload" }), s).name).toBe("session.chat");
  });

  it("names a resource by its file and a request's own segment by its scrubbed name, with no host or address left", () => {
    expect(scrubSpan(span("main-P3jYeJwi.js", { "sentry.op": "resource.script", "url.full": "https://hub.example.com/assets/main-P3jYeJwi.js" }), s).name).toBe("/assets/main-P3jYeJwi.js");
    const own = scrubSpan({ ...span("GET https://hub.example.com/api/v1/inbox", { "sentry.op": "http.client", "url.full": "https://hub.example.com/api/v1/inbox", "sentry.segment.name": "GET hub.example.com" }), is_segment: true }, s);
    expect(own.attributes["sentry.segment.name"]).toBe("GET /api/v1/inbox");
    const child = scrubSpan(span("Main UI thread blocked", { "sentry.op": "ui.long-animation-frame", "sentry.segment.name": "GET hub.example.com:8443 via 192.0.2.10:18660" }), s);
    expect(child.attributes["sentry.segment.name"]).toBe("GET <host>:8443 via <host>");
  });

  it("keeps a long frame's script by path and never its invoker", () => {
    const out = scrubSpan(span("Main UI thread blocked", {
      "sentry.op": "ui.long-animation-frame",
      "browser.script.invoker": 'TEXTAREA#draft-abc.oninput',
      "browser.script.source_url": "https://hub.example.com/assets/client-Ab12Cd34.js",
      "browser.script.source_function_name": "cp",
    }), s);
    expect(out.attributes).toEqual({ "sentry.op": "ui.long-animation-frame", "browser.script.source_url": "/assets/client-Ab12Cd34.js", "browser.script.source_function_name": "cp" });
  });
});
