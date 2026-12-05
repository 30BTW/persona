// @vitest-environment jsdom
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, describe, expect, it, vi } from "vitest";
import { EvidenceLink } from "./EvidenceLink";

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("EvidenceLink URL validation", () => {
  it("renders valid PR/MR and external links", () => {
    const pr = renderToStaticMarkup(<EvidenceLink todoId="t1" link="https://github.com/org/repo/pull/12" />);
    expect(pr).toContain('href="https://github.com/org/repo/pull/12"');
    expect(pr).toContain("PR #12");
    expect(pr).toContain('rel="noopener noreferrer"');
  });

  it("rewrites same-port loopback hub links to relative in-app links when browsing via remote IP, leaving other ports external", () => {
    vi.stubGlobal("location", { origin: "http://192.0.2.50:18660", href: "http://192.0.2.50:18660/persona", pathname: "/persona", search: "" });
    const subagent = renderToStaticMarkup(<EvidenceLink todoId="t1" link="http://127.0.0.1:18660/s/m1/child-1" />);
    expect(subagent).toContain('data-decision-link="internal"');
    expect(subagent).toContain('href="/s/m1/child-1"');
    expect(subagent).not.toContain("127.0.0.1");

    const otherPort = renderToStaticMarkup(<EvidenceLink todoId="t1" link="http://127.0.0.1:5173/s/m1/child-1" />);
    expect(otherPort).toContain('data-decision-link="external"');
    expect(otherPort).toContain('href="http://127.0.0.1:5173/s/m1/child-1"');
  });

  it("drops links with credentials, backslash authority confusion, single-slash paths, or non-http schemes", () => {
    for (const bad of [
      "https://user:pass@example.com/org/repo/pull/12",
      "https://evil.example\\@example.com/org/repo/pull/12",
      "https:/org/repo/pull/12",
      "javascript:alert(1)",
      "https://example.com/\nfoo",
    ]) {
      expect(renderToStaticMarkup(<EvidenceLink todoId="t1" link={bad} />), bad).toBe("");
    }
  });
});
