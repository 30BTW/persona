import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const css = readFileSync(join(root, "popup.css"), "utf8");
const html = readFileSync(join(root, "popup.html"), "utf8");

function stripComments(source) {
  return source.replace(/\/\*[\s\S]*?\*\//g, "");
}

function parseRules(source) {
  const rules = [];
  const cleaned = stripComments(source);
  for (const match of cleaned.matchAll(/([^{}@]+)\{([^{}]+)\}/g)) {
    const selectors = match[1]
      .split(",")
      .map((s) => s.trim())
      .filter(Boolean);
    const declarations = {};
    for (const part of match[2].split(";")) {
      const idx = part.indexOf(":");
      if (idx === -1) continue;
      const prop = part.slice(0, idx).trim().toLowerCase();
      const value = part.slice(idx + 1).trim();
      if (prop) declarations[prop] = value;
    }
    rules.push({ selectors, declarations });
  }
  return rules;
}

function propsForSelector(rules, selector) {
  const merged = {};
  for (const rule of rules) {
    if (rule.selectors.includes(selector)) {
      Object.assign(merged, rule.declarations);
    }
  }
  return merged;
}

test("popup.css declares static border-box sizing and fixed 360px width on both html and body without 100vw clamping", () => {
  const rules = parseRules(css);

  for (const sel of ["*", "*::before", "*::after"]) {
    assert.equal(
      propsForSelector(rules, sel)["box-sizing"],
      "border-box",
      `${sel} must set box-sizing: border-box statically in popup.css`,
    );
  }

  for (const sel of ["html", "body"]) {
    const props = propsForSelector(rules, sel);
    assert.equal(props.width, "360px", `${sel} must establish 360px width on first paint`);
    assert.equal(props["min-width"], "360px", `${sel} must lock min-width to 360px`);
    assert.equal(props["overflow-x"], "hidden", `${sel} must prevent stray horizontal scrollbars`);
    assert.equal(
      /\b100vw\b/.test(props["max-width"] || ""),
      false,
      `${sel} must not use max-width: 100vw, which traps Chrome extension popups at narrow initial viewports`,
    );
  }

  assert.equal(/\b100vw\b/.test(stripComments(css)), false, "popup.css must not clamp width with 100vw");
});

test("popup.css bounds shell, card, row-actions, and buttons against horizontal overflow", () => {
  const rules = parseRules(css);

  for (const sel of [".shell", ".card"]) {
    const props = propsForSelector(rules, sel);
    assert.equal(props.width, "100%", `${sel} must fill the popup width cleanly`);
    assert.equal(props["min-width"], "0", `${sel} must allow flex/grid descendants to shrink`);
  }

  const rowActions = propsForSelector(rules, ".row-actions");
  assert.equal(rowActions.display, "flex");
  assert.equal(rowActions["flex-wrap"], "wrap", ".row-actions must wrap rather than overflow .card");
  assert.equal(rowActions["min-width"], "0");

  const rowActionBtn = propsForSelector(rules, ".row-actions > .btn");
  assert.equal(rowActionBtn["min-width"], "0", ".row-actions > .btn must allow shrinking inside flex row");
  assert.match(rowActionBtn.flex || "", /^1\s+1\s+0(?:px)?$/, ".row-actions > .btn must distribute width evenly");

  const btn = propsForSelector(rules, ".btn");
  assert.equal(btn["max-width"], "100%", ".btn must never exceed its container width");
  assert.equal(btn.overflow, "hidden", ".btn must clip overflowing text instead of breaking out of .card");
  assert.equal(btn["text-overflow"], "ellipsis");
});

test("popup.html loads popup.css statically and keeps QR/confirm action buttons inside #view-qr .row-actions", () => {
  assert.match(html, /<link\s+rel="stylesheet"\s+href="popup\.css"\s*\/?>/);
  const qrSection = html.match(/<section id="view-qr"[^>]*>([\s\S]*?)<\/section>/);
  assert.ok(qrSection, "#view-qr section must exist");
  assert.match(qrSection[1], /id="confirm-form"/);
  assert.match(qrSection[1], /<div class="row-actions">[\s\S]*id="qr-back-btn"[\s\S]*id="qr-refresh-btn"[\s\S]*<\/div>/);
});
