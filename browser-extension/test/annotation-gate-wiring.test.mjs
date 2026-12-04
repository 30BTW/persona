import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

// Source-level wiring guards for the Dia/Mac regression that pure logic tests
// cannot reach: the content gate was AND-ing the unrelated text-selection
// floating-button switch, and the popup CTA closed unconditionally so a blocked
// or undelivered start looked like "button does nothing".
const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const content = readFileSync(join(root, "content.js"), "utf8");
const popup = readFileSync(join(root, "popup.js"), "utf8");
const annotationMode = readFileSync(join(root, "annotation-mode.js"), "utf8");

test("picker gate is independent of the text-selection floating-button switch", () => {
  // Slice the actual gate function body and forbid ANY reference to the
  // unrelated selection-button flag, so both the old `&& showSelectionButton
  // !== false` form and an equivalent `|| showSelectionButton === false` are
  // caught (mutation-verified).
  const start = content.indexOf("function annotationGateState()");
  assert.ok(start >= 0, "annotationGateState must exist");
  const body = content.slice(start, content.indexOf("function annotationAllowedOnPage", start));
  assert.ok(body.length > 0);
  assert.doesNotMatch(body, /showSelectionButton/);
  // The gate feeds only its own switch plus the URL decision (called directly or
  // through a local `gate` alias of PersonaAnnotationLogic.annotationGate).
  assert.match(body, /\b(?:annotationGate|gate)\(\{\s*annotateEnabled,\s*urlAllowed\s*\}\)/);
});

test("popup CTA closes only after res.ok and renders a retryable failure otherwise", () => {
  assert.match(popup, /if\s*\(\s*res\.ok\s*\)\s*\{[\s\S]{0,120}?window\.close\(\)/);
  assert.match(popup, /showPickerStatus/);
  assert.match(popup, /pickElementRetry/);
  // The old unconditional close inside the sendMessage callback is gone: there
  // must be no `() => { ... window.close() }` that ignores the response.
  assert.doesNotMatch(popup, /sendMessage\([^)]*startAnnotationFromPopup[\s\S]{0,200}?\(\)\s*=>\s*\{[^}]*window\.close\(\)/);
});

test("off-state CTA stays clickable (aria-disabled) and explains instead of a dead native-disabled click", () => {
  // Mac pass found that setting the native `disabled` property made the greyed
  // CTA swallow clicks, so the promised inline guidance was unreachable.
  assert.doesNotMatch(popup, /pickElementBtn\.disabled\s*=/);
  assert.match(popup, /setAttribute\(\s*["']aria-disabled["']/);
  assert.match(popup, /removeAttribute\(\s*["']disabled["']\s*\)/);
  // The click handler branches on the switch and shows the disabled hint.
  const launchStart = popup.indexOf("function launchPickerForActiveTab");
  const launchBody = popup.slice(launchStart, launchStart + 700);
  assert.match(launchBody, /!toggleAnnotateBtn\.checked/);
  assert.match(launchBody, /popupPickElementDisabledHint/);
});

test("annotation composer reuses one clientMsgId across uncertain retries (P3 duplicate guard)", () => {
  // The old code sent clientMsgId: undefined on every click, so a manual retry
  // after a timeout/5xx/429 minted a new op id and could double-post.
  assert.doesNotMatch(annotationMode, /clientMsgId:\s*undefined/);
  assert.match(annotationMode, /let annotationAttemptId/);
  assert.match(annotationMode, /preserveAnnotationOpId/);
  assert.match(annotationMode, /clientMsgId:\s*attemptId/);
  // Uncertain transport/no-response outcomes must request preservation.
  assert.match(annotationMode, /resolve\(\{\s*ok:\s*false,\s*preserveOpId:\s*true/);
});

test("health capability treats a missing features list as unknown (P1 public /health)", async () => {
  // Behavioral guard via the real ESM hub-client, not just source text.
  const { checkHubHealth } = await import("../lib/hub-client.js");
  const noFeatures = await checkHubHealth("https://persona.example.com", {
    fetchFn: async () => new Response(JSON.stringify({ ok: true }), { status: 200 }),
  });
  assert.equal(noFeatures.browserQrLogin, "unknown");
  assert.equal(noFeatures.supportsBrowserQrLogin, true);
  const explicitNo = await checkHubHealth("http://lan-hub:18660", {
    fetchFn: async () => new Response(JSON.stringify({ ok: true, features: ["x"] }), { status: 200 }),
  });
  assert.equal(explicitNo.supportsBrowserQrLogin, false);
});
