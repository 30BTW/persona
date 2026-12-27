// @vitest-environment jsdom
import DOMPurify from "dompurify";
import { describe, expect, it, vi } from "vitest";
import {
  personaMermaidConfig,
  polishMermaidSvg,
  resolvePersonaPalette,
  snapZoomMeasuredWidth,
  withZoomSafeMeasure,
} from "./mermaid-theme";

describe("Persona Mermaid theme and SVG post-processing", () => {
  it("builds Persona-native base theme config for light/dark modes and resolves live host palette tokens", () => {
    const light = personaMermaidConfig(false, { pie1: "#1f6feb" });
    const dark = personaMermaidConfig(true, { pie1: "#1f6feb" });
    expect(light.theme).toBe("base");
    expect(dark.theme).toBe("base");
    expect(light.look).toBe("classic");
    expect(dark.look).toBe("classic");
    expect(light.themeVariables.primaryColor).toBe("#f7f7f9");
    expect(dark.themeVariables.pieStrokeColor).toBe("#161618");
    // Border ghosting removal: drop-shadow stripped and edge labels use single-border pills.
    expect(dark.themeCSS).toContain("filter: none !important");
    expect(dark.themeCSS).toContain(".edgeLabel rect { fill: transparent !important; stroke: none !important; opacity: 0 !important; }");
    expect(dark.themeCSS).toContain(".edgeLabel .labelBkg");
    expect(light.flowchart.curve).toBe("basis");
    expect(dark.flowchart.padding).toBe(12);
    expect(dark.flowchart.wrappingWidth).toBe(200);

    // Live host palette sync reads CSS custom properties and falls back when values are absent or non-color.
    const fakeDoc = {
      documentElement: {} as HTMLElement,
      defaultView: {
        getComputedStyle: () => ({
          getPropertyValue: (name: string) => ({
            "--surface": "#1c1b18",
            "--page": "#141311",
            "--inset": "#11100e",
            "--ink": "#f5f2eb",
            "--ink-2": "#b8b2a6",
            "--ink-3": "#857f74",
            "--line": "#2e2b26",
            "--line-strong": "#433f38",
            "--accent": "not-a-color",
          }[name] ?? ""),
        }),
      },
    } as unknown as Document;

    const warmDark = resolvePersonaPalette(true, fakeDoc);
    expect(warmDark.surface).toBe("#1c1b18");
    expect(warmDark.ink).toBe("#f5f2eb");
    expect(warmDark.lineStrong).toBe("#433f38");
    expect(warmDark.accent).toBe("#3d9aff"); // invalid token falls back to dark default

    const customConfig = personaMermaidConfig(true, { pie1: "#1f6feb" }, warmDark);
    expect(customConfig.themeVariables.background).toBe("#1c1b18");
    expect(customConfig.themeVariables.primaryBorderColor).toBe("#433f38");
  });

  it("rounds flowchart nodes, flattens decision diamonds, snaps connected edges, widens single-line labels, and strips empty label rects", () => {
    const raw = [
      `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 300 300">`,
      `<g class="edgePaths"><path id="g-L_A_P_0" class="flowchart-link" d="M100,20L100,46"></path><path id="g-L_P_B_0" class="flowchart-link" d="M100,150L100,210"></path></g>`,
      `<g class="cluster"><rect x="0" y="0" width="180" height="180"></rect></g>`,
      `<g class="edgeLabel"><rect x="10" y="10" width="30" height="16"></rect></g>`,
      `<g class="node" id="single"><rect class="basic label-container" style="fill:#ffffff;stroke:#dc2626" x="20" y="20" width="100" height="40"></rect>`,
      `<g class="label" transform="translate(-45, -18)"><rect></rect><foreignObject width="90" height="36"><div style="display: table-cell; white-space: nowrap; max-width: 200px; color:#b91c1c"><span class="nodeLabel">Validation Error</span></div></foreignObject></g></g>`,
      `<g class="node" id="wrapped"><rect class="basic label-container" x="20" y="80" width="200" height="56"></rect>`,
      `<g class="label" transform="translate(-100, -24)"><foreignObject width="200" height="48"><div style="display: table; white-space: break-spaces; max-width: 200px;"><span class="nodeLabel">Multi-line description text</span></div></foreignObject></g></g>`,
      `<g class="node" id="g-flowchart-P-1" transform="translate(100, 100)"><polygon points="0,-50 50,0 0,50 -50,0" class="label-container"></polygon><foreignObject width="60" height="20"></foreignObject></g>`,
      `</svg>`,
    ].join("");
    const out = polishMermaidSvg(raw, false);
    const host = document.createElement("div");
    host.innerHTML = out;

    expect(host.querySelector(".cluster rect")?.getAttribute("rx")).toBe("10");
    expect(host.querySelector(".edgeLabel rect")?.getAttribute("rx")).toBe("6");
    expect(host.querySelector("#single rect.label-container")?.getAttribute("rx")).toBe("8");
    expect(host.querySelector("#single rect.label-container")?.getAttribute("width")).toBe("114");
    expect(host.querySelector("#single .label rect")).toBeNull();

    // Single-line foreignObject widens symmetrically without losing white-space: nowrap.
    expect(host.querySelector("#single foreignObject")?.getAttribute("width")).toBe("104");
    expect(host.querySelector("#single foreignObject")?.getAttribute("height")).toBe("42");
    expect(host.querySelector("#single g.label")?.getAttribute("transform")).toBe("translate(-52, -21)");
    const singleDivStyle = host.querySelector("#single foreignObject div")?.getAttribute("style") ?? "";
    expect(singleDivStyle).toContain("white-space: nowrap");
    expect(singleDivStyle).toContain("width:100%");
    expect(singleDivStyle).toContain("max-width:none");

    // Multi-line wrapped foreignObject only gets vertical breathing room, keeping its wrap width intact.
    expect(host.querySelector("#wrapped foreignObject")?.getAttribute("width")).toBe("200");
    expect(host.querySelector("#wrapped foreignObject")?.getAttribute("height")).toBe("54");
    expect(host.querySelector("#wrapped g.label")?.getAttribute("transform")).toBe("translate(-100, -27)");

    // Decision polygon replaced by flatter rounded Bezier path and incoming/outgoing edges snapped flush.
    expect(host.querySelector("#g-flowchart-P-1 polygon")).toBeNull();
    const dPath = host.querySelector("#g-flowchart-P-1 path.persona-decision")?.getAttribute("d") ?? "";
    expect(dPath).toContain("Q");
    expect(dPath).not.toContain("-50");
    expect(host.querySelector("#g-L_A_P_0")?.getAttribute("d")).toBe("M100,20L100,46L100,55.3");
    expect(host.querySelector("#g-L_P_B_0")?.getAttribute("d")).toBe("M100,140.7L100,150L100,210");
  });

  it("harmonizes author-hardcoded light fills, dark strokes, semantic red/green/blue washes, and pastel fills in dark mode while staying DOMPurify-safe", () => {
    const raw = [
      `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 240 320">`,
      `<g class="node" id="fail">`,
      `<rect class="basic label-container" style="fill:#ffffff !important;stroke:#dc2626 !important;stroke-width:2px !important" x="0" y="0" width="120" height="48"></rect>`,
      `<foreignObject width="110" height="40"><div style="color:#b91c1c !important"><span class="nodeLabel">Halt on Error</span></div></foreignObject>`,
      `</g>`,
      `<g class="node" id="ok">`,
      `<rect class="basic label-container" style="fill:#ffffff;stroke:#16a34a" x="0" y="60" width="120" height="48"></rect>`,
      `<foreignObject width="110" height="40"><div style="color:#15803d"><span class="nodeLabel">Ready</span></div></foreignObject>`,
      `</g>`,
      `<g class="node" id="info">`,
      `<rect class="basic label-container" style="fill:#ffffff;stroke:#2563eb" x="0" y="120" width="120" height="48"></rect>`,
      `<foreignObject width="110" height="40"><div style="color:#1d4ed8"><span class="nodeLabel">Dispatch</span></div></foreignObject>`,
      `</g>`,
      `<g class="node" id="plain">`,
      `<rect class="basic label-container" style="fill:#ffffff;stroke:#334155" x="0" y="180" width="120" height="48"></rect>`,
      `<foreignObject width="110" height="40"><div style="color:#0f172a"><span class="nodeLabel">Start State</span></div></foreignObject>`,
      `</g>`,
      `<g class="node" id="decision">`,
      `<polygon points="0,-50 50,0 0,50 -50,0" style="fill:#ffffff;stroke:#334155"></polygon>`,
      `</g>`,
      `<g class="node" id="pastel">`,
      `<rect class="basic label-container" style="fill:#eff6ff;stroke:#2563eb" x="0" y="240" width="120" height="48"></rect>`,
      `</g>`,
      `</svg>`,
    ].join("");
    const out = polishMermaidSvg(raw, true);
    const host = document.createElement("div");
    host.innerHTML = out;

    // Neutral white/slate nodes become dark Persona surfaces, never glaring white.
    expect(host.querySelector("#plain rect")?.getAttribute("style")).toContain("fill:#212126");
    expect(host.querySelector("#plain rect")?.getAttribute("style")).toContain("stroke:#3e3e49");
    expect(host.querySelector("#plain div")?.getAttribute("style")).toContain("color:#f0f0f4");

    // Decision diamond gets rounded path and subtle tonal lift.
    const decisionPath = host.querySelector("#decision path.persona-decision");
    expect(decisionPath).not.toBeNull();
    expect(decisionPath?.getAttribute("style")).toContain("fill:#25252e");
    expect(decisionPath?.getAttribute("style")).toContain("stroke:#484857");

    // Semantic red, green, and blue nodes get distinct dark semantic washes + lifted strokes and text.
    const washes = new Set<string>();
    for (const [id, rawStroke, rawText] of [
      ["#fail", "#dc2626", "#b91c1c"],
      ["#ok", "#16a34a", "#15803d"],
      ["#info", "#2563eb", "#1d4ed8"],
    ] as const) {
      const rectStyle = host.querySelector(`${id} rect`)?.getAttribute("style") ?? "";
      const textStyle = host.querySelector(`${id} div`)?.getAttribute("style") ?? "";
      expect(rectStyle).not.toContain("#ffffff");
      expect(rectStyle).not.toContain("fill:#212126");
      expect(rectStyle).not.toContain(rawStroke);
      expect(textStyle).not.toContain(rawText);
      const fillMatch = /fill:(#[0-9a-f]{6})/.exec(rectStyle);
      expect(fillMatch).not.toBeNull();
      washes.add(fillMatch![1]);
    }
    expect(washes.size).toBe(3);

    // Pastel blue fill becomes a dark blue tint rather than neutral gray.
    const pastelFill = host.querySelector("#pastel rect")?.getAttribute("style") ?? "";
    expect(pastelFill).not.toContain("#eff6ff");
    expect(pastelFill).not.toContain("#212126");

    // Must round-trip cleanly through mermaid-cache's exact DOMPurify verification.
    const sanitized = DOMPurify.sanitize(out, {
      ADD_TAGS: ["foreignobject"],
      ADD_ATTR: ["dominant-baseline"],
      HTML_INTEGRATION_POINTS: { foreignobject: true },
      RETURN_DOM: true,
    });
    const root = sanitized.firstChild;
    expect(root instanceof Element ? root.outerHTML : "").toBe(out);
  });

  it("snaps subpixel non-100% zoom float drift to maxWidth while leaving genuinely shorter labels untouched", async () => {
    // Pure helper checks.
    expect(snapZoomMeasuredWidth(199.989, "200px", "nowrap")).toBe(200);
    expect(snapZoomMeasuredWidth(200.42, "200px", "nowrap")).toBe(200);
    expect(snapZoomMeasuredWidth(142, "200px", "nowrap")).toBeNull();
    expect(snapZoomMeasuredWidth(200, "200px", "nowrap")).toBeNull();
    expect(snapZoomMeasuredWidth(199.989, "200px", "normal")).toBeNull();
    expect(snapZoomMeasuredWidth(199.989, "50%", "nowrap")).toBeNull();

    // End-to-end withZoomSafeMeasure wrapper check + prototype restoration.
    const longLabel = document.createElement("div");
    longLabel.style.maxWidth = "200px";
    longLabel.style.whiteSpace = "nowrap";

    const shortLabel = document.createElement("div");
    shortLabel.style.maxWidth = "200px";
    shortLabel.style.whiteSpace = "nowrap";

    const spy = vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      if (this === longLabel) return new DOMRect(0, 0, 199.989, 20);
      if (this === shortLabel) return new DOMRect(0, 0, 142, 20);
      return new DOMRect(0, 0, 0, 0);
    });

    const origProtoMethod = HTMLElement.prototype.getBoundingClientRect;
    try {
      const measured = await withZoomSafeMeasure(async () => ({
        longWidth: longLabel.getBoundingClientRect().width,
        shortWidth: shortLabel.getBoundingClientRect().width,
      }));
      expect(measured.longWidth).toBe(200);
      expect(measured.shortWidth).toBe(142);
      expect(HTMLElement.prototype.getBoundingClientRect).toBe(origProtoMethod);
      expect(longLabel.getBoundingClientRect().width).toBe(199.989);

      // Restores prototype method even when the render callback rejects.
      await expect(
        withZoomSafeMeasure(async () => {
          throw new Error("render boom");
        }),
      ).rejects.toThrow("render boom");
      expect(HTMLElement.prototype.getBoundingClientRect).toBe(origProtoMethod);
    } finally {
      spy.mockRestore();
    }
  });
});
