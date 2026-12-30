// @vitest-environment node
import { describe, expect, it } from "vitest";
import { readFileSync } from "node:fs";
import { firstScreenCss, FRAMES, neededClasses } from "./first-screen-css";

const strip = (css: string) => css.replace(/\s+/g, "");

describe("the first screen's part of the stylesheet", () => {
  it("counts the classes a rule cannot do without, not those it can match without", () => {
    expect(neededClasses(".a .b:hover > .c")).toEqual(["a", "b", "c"]);
    expect(neededClasses(".a:not(.b):where(.dark, .dark *)")).toEqual(["a"]);
    expect(neededClasses(":is(.a, .b) .c:has(> .d)")).toEqual(["c"]);
    expect(neededClasses(".\\[\\@media\\(hover\\:none\\)\\]\\:pr-11")).toEqual(["[@media(hover:none)]:pr-11"]);
    expect(neededClasses(".w-1\\/2 .\\32 xl")).toEqual(["w-1/2", "2xl"]);
    expect(neededClasses("html[data-x='.y'] .a[href$=\".webp\"]:is(.b, [c='.d)'])")).toEqual(["a"]);
    expect(neededClasses(".a:-webkit-any(.b, .c)")).toEqual(["a"]);
    expect(neededClasses(".a[href='x]y.z'] .b")).toEqual(["a", "b"]);
    expect(neededClasses("a:hover, *")).toEqual([]);
  });

  it("leaves out only rules that need a class the code never names, and keeps the rest in order", () => {
    const css = "@layer base, utilities;:root{--x:1}@layer utilities{.p-1{padding:1px}.p-2{padding:2px}.p-3:not(.p-9){padding:3px}@media (hover:hover){.hover\\:p-4:hover{padding:4px}}}@keyframes k{0%{opacity:0}}.gone,.p-1{color:red}td{border:0}";
    expect(strip(firstScreenCss(css, 'x="p-1 p-3"'))).toBe(strip("@layer base, utilities;:root{--x:1}@layer utilities{.p-1{padding:1px}.p-3:not(.p-9){padding:3px}}@keyframes k{0%{opacity:0}}.gone,.p-1{color:red}td{border:0}"));
  });

  it("keeps a rule whose class a script writes with its own escapes", () => {
    expect(firstScreenCss(".content-\\[\\'\\\\201c\\'\\]{color:red}", "content-['\\\\201c']")).toContain("color:red");
  });

  it("keeps the rules that hold the side panel beside the chat and the search dialog on the screen", () => {
    const code = FRAMES.map((file) => readFileSync(new URL(`./${file}`, import.meta.url), "utf8")).join("\n");
    const css = ".lg\\:w-\\(--panel-w\\){width:var(--panel-w)}.lg\\:inset-auto{inset:auto}.lg\\:h-auto{height:auto}.lg\\:shrink-0{flex-shrink:0}.max-h-\\[52vh\\]{max-height:52vh}";
    expect(strip(firstScreenCss(css, code))).toBe(strip(css));
    expect(firstScreenCss(css, "")).toBe("");
  });

  it("keeps every rule when the code names every class", () => {
    const css = ".a{color:red}.b .a{color:blue}@media print{.b{color:black}}";
    expect(strip(firstScreenCss(css, "a b"))).toBe(strip(css));
  });

  it("declares the cascade layer order before any other style, script or stylesheet of the page", () => {
    const html = readFileSync(new URL("../index.html", import.meta.url), "utf8");
    const order = "<style>@layer properties, theme, base, components, utilities;</style>";
    expect(html).toContain(order);
    expect(html.search(/<style|<script|<link[^>]*rel="stylesheet"/)).toBe(html.indexOf(order));
  });

  it("keeps Source Serif 4 out of the primary stylesheet and first-screen CSS", () => {
    const styles = readFileSync(new URL("./styles.css", import.meta.url), "utf8");
    const html = readFileSync(new URL("../index.html", import.meta.url), "utf8");
    expect(styles).not.toContain("Source Serif 4");
    expect(firstScreenCss(styles, html)).not.toContain("Source Serif 4");
    expect(html).not.toMatch(/<link[^>]*serif/i);
  });
});
