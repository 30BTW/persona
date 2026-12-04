// Atlas-like page annotation mode. Loaded before content.js; exposes
// globalThis.__personaStartAnnotation which content.js's command message calls.
// Isolated Shadow DOM overlay: click an element to describe it, or drag a region;
// hold Space to temporarily interact with the page; crops captureVisibleTab and
// sends {text <persona-context kind="annotation">, images:[{mime,data}]} via background.
(() => {
  if (globalThis.__personaAnnotationLoaded) return;
  globalThis.__personaAnnotationLoaded = true;

  const logic = () => globalThis.PersonaAnnotationLogic;
  let host = null;
  let shadow = null;
  let active = false;
  let spaceDown = false;
  let drag = null;
  // "inspect" = DevTools-like DOM tree picker (default); "region" = drag rectangle fallback.
  let mode = "inspect";
  // Element the highlight currently follows (mouse hover, moved by arrow keys / Alt+wheel).
  let currentEl = null;
  // Shift+click multi-selection; a plain click replaces it with one element and composes.
  let picked = [];
  let lastTarget = null;
  let lastKind = "element";
  let lastRect = null;

  function i18n(key, fallback) {
    try {
      return chrome.i18n.getMessage(key) || fallback;
    } catch {
      return fallback;
    }
  }

  const CSS = `
  :host{all:initial}
  .veil{position:fixed;inset:0;z-index:2147483646;cursor:crosshair;background:rgba(17,24,39,.06);pointer-events:none}
  .veil.passthrough{background:transparent}
  .bar,.composer{pointer-events:auto}
  .hit{position:fixed;z-index:2147483646;pointer-events:none;border:2px solid #3b82f6;background:rgba(59,130,246,.14);border-radius:4px}
  .hit.picked{border-color:#7c3aed;background:rgba(124,58,237,.16)}
  .pick-box{position:fixed;z-index:2147483646;pointer-events:none;border:2px solid #7c3aed;background:rgba(124,58,237,.12);border-radius:4px}
  .badge{position:fixed;z-index:2147483647;pointer-events:none;max-width:70vw;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;
       background:#2563eb;color:#fff;font:600 11.5px/1.4 ui-monospace,SFMono-Regular,Menlo,monospace;padding:2px 7px;border-radius:6px;
       box-shadow:0 2px 8px rgba(0,0,0,.25)}
  .region{position:fixed;z-index:2147483646;pointer-events:none;border:2px dashed #2563eb;background:rgba(37,99,235,.16)}
  .bar{position:fixed;top:14px;left:50%;transform:translateX(-50%);z-index:2147483647;display:flex;gap:8px;align-items:center;
       max-width:calc(100vw - 24px);background:#111827;color:#fff;font:500 13px/1.3 system-ui,sans-serif;padding:8px 12px;border-radius:999px;box-shadow:0 8px 24px rgba(0,0,0,.3)}
  .bar .hint{white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
  .bar button{border:0;border-radius:999px;padding:5px 12px;font:600 12.5px system-ui;cursor:pointer;white-space:nowrap}
  .bar .primary{background:#fff;color:#111827}.bar .ghost{background:rgba(255,255,255,.16);color:#fff}
  .bar .mode-on{background:#3b82f6;color:#fff}
  .bar .count{background:#7c3aed;color:#fff;border-radius:999px;padding:2px 8px;font-size:11.5px;font-weight:700;white-space:nowrap}
  .composer{position:fixed;z-index:2147483647;width:min(360px,calc(100vw - 24px));background:#fff;color:#111827;border:1px solid rgba(0,0,0,.14);
       border-radius:14px;box-shadow:0 16px 44px rgba(0,0,0,.28);padding:12px;display:flex;flex-direction:column;gap:9px;font:13px/1.45 system-ui,sans-serif}
  .composer h4{margin:0;font-size:13.5px;font-weight:700}
  .composer img{width:100%;max-height:190px;object-fit:contain;border-radius:9px;border:1px solid rgba(0,0,0,.1);background:#f5f5f7}
  .composer textarea{width:100%;min-height:64px;resize:vertical;border:1px solid rgba(0,0,0,.16);border-radius:10px;padding:8px 10px;font:inherit;outline:none}
  .meta{font-size:11.5px;color:#52525b;max-height:64px;overflow:auto;word-break:break-all}
  .row{display:flex;justify-content:flex-end;gap:8px}
  .row button{height:30px;padding:0 13px;border-radius:8px;border:1px solid rgba(0,0,0,.16);background:#fff;cursor:pointer;font-weight:600}
  .row .send{background:#111827;color:#fff;border-color:#111827}
  .err{color:#b91c1c;font-size:12px}
  `;

  function ensureHost() {
    if (host) return;
    host = document.createElement("div");
    host.id = "persona-annotation-host";
    shadow = host.attachShadow({ mode: "open" });
    const style = document.createElement("style");
    style.textContent = CSS;
    shadow.appendChild(style);
    (document.documentElement || document.body).appendChild(host);
  }

  function removeHost() {
    host?.remove();
    host = null;
    shadow = null;
  }

  function setHit(rect, opts = {}) {
    let el = shadow.querySelector(".hit");
    if (!rect) { el?.remove(); return; }
    if (!el) {
      el = document.createElement("div");
      el.className = "hit";
      shadow.appendChild(el);
    }
    el.classList.toggle("picked", Boolean(opts.picked));
    el.style.left = `${rect.x}px`;
    el.style.top = `${rect.y}px`;
    el.style.width = `${rect.width}px`;
    el.style.height = `${rect.height}px`;
  }

  function setBadge(text, rect) {
    let el = shadow.querySelector(".badge");
    if (!text || !rect) { el?.remove(); return; }
    if (!el) {
      el = document.createElement("div");
      el.className = "badge";
      shadow.appendChild(el);
    }
    el.textContent = text;
    // Prefer the top-left just above the highlight; flip below near the viewport top.
    const bw = el.offsetWidth || 120;
    let x = Math.min(Math.max(6, rect.x), innerWidth - bw - 6);
    let y = rect.y - 24;
    if (y < 6) y = rect.y + rect.height + 4;
    el.style.left = `${x}px`;
    el.style.top = `${y}px`;
  }

  function renderPickedBoxes() {
    shadow.querySelectorAll(".pick-box").forEach((n) => n.remove());
    for (const el of picked) {
      if (!el || !el.isConnected) continue;
      const r = el.getBoundingClientRect();
      const box = document.createElement("div");
      box.className = "pick-box";
      box.style.left = `${Math.round(r.x)}px`;
      box.style.top = `${Math.round(r.y)}px`;
      box.style.width = `${Math.round(r.width)}px`;
      box.style.height = `${Math.round(r.height)}px`;
      shadow.appendChild(box);
    }
    const count = shadow.querySelector(".bar .count");
    if (count) {
      count.hidden = picked.length <= 1;
      count.textContent = String(picked.length);
    }
  }

  function highlightCurrent() {
    if (!currentEl || !currentEl.isConnected) {
      currentEl = null;
      setHit(null);
      setBadge("", null);
      return;
    }
    const r = currentEl.getBoundingClientRect();
    const rect = { x: r.x, y: r.y, width: r.width, height: r.height };
    const isPicked = picked.includes(currentEl);
    setHit(rect, { picked: isPicked });
    setBadge(logic().elementBadge(currentEl, rect), rect);
  }

  function navigateTree(action) {
    const next = logic().moveInTree(currentEl || document.body, action);
    if (next) {
      currentEl = next;
      try { next.scrollIntoView?.({ block: "nearest", inline: "nearest" }); } catch { /* noop */ }
      highlightCurrent();
    }
  }

  function setRegion(rect) {
    let el = shadow.querySelector(".region");
    if (!rect) { el?.remove(); return; }
    if (!el) {
      el = document.createElement("div");
      el.className = "region";
      shadow.appendChild(el);
    }
    el.style.left = `${rect.x}px`;
    el.style.top = `${rect.y}px`;
    el.style.width = `${rect.width}px`;
    el.style.height = `${rect.height}px`;
  }

  function eventPoint(e) {
    return { x: e.clientX, y: e.clientY };
  }

  function pickElementAt(clientX, clientY) {
    const el = document.elementFromPoint(clientX, clientY);
    return el && el.nodeType === 1 && !host.contains(el) ? el : null;
  }

  function onMove(e) {
    if (spaceDown) return;
    // Never retarget the highlight onto our own bar/composer/shadow nodes.
    if (e.composedPath?.().some((n) => n === host || (shadow && n.getRootNode && n.getRootNode() === shadow))) return;
    if (mode === "region") {
      if (drag) {
        const rect = logic().normalizeRect(drag.start, eventPoint(e), innerWidth, innerHeight);
        setRegion(rect);
        drag.rect = rect;
      }
      return;
    }
    // Inspect mode: hover follows the DOM element under the cursor (DevTools style).
    const el = pickElementAt(e.clientX, e.clientY);
    if (el && el !== currentEl) {
      currentEl = el;
      highlightCurrent();
    }
  }

  function onWheel(e) {
    // Alt + wheel = walk the DOM tree without moving the pointer (Atlas/DevTools-like).
    if (mode !== "inspect" || !e.altKey || spaceDown) return;
    e.preventDefault();
    e.stopPropagation();
    navigateTree(e.deltaY < 0 ? "parent" : "child");
  }

  function onDown(e) {
    if (spaceDown || e.button !== 0) return;
    if (e.composedPath().some((n) => n === host)) return;
    e.preventDefault();
    e.stopPropagation();
    if (mode === "region") drag = { start: eventPoint(e), rect: null };
  }

  function onUp(e) {
    if (spaceDown || e.button !== 0) return;
    if (e.composedPath().some((n) => n === host)) return;
    e.preventDefault();
    e.stopPropagation();
    if (mode === "region") {
      if (!drag) return;
      const rect = logic().normalizeRect(drag.start, eventPoint(e), innerWidth, innerHeight);
      setRegion(null);
      drag = null;
      if (logic().isUsefulRect(rect)) {
        lastKind = "region";
        lastRect = rect;
        lastTarget = null;
        void captureAndCompose(rect, null);
      }
      return;
    }
    // Inspect mode: click selects; Shift+click toggles into a multi-selection.
    const el = pickElementAt(e.clientX, e.clientY) || currentEl;
    if (!el) return;
    currentEl = el;
    if (e.shiftKey) {
      picked = logic().togglePicked(picked, el);
      renderPickedBoxes();
      highlightCurrent();
      return;
    }
    picked = [el];
    renderPickedBoxes();
    commitElements([el]);
  }

  function commitElements(els) {
    const list = (els || []).filter(Boolean);
    if (!list.length) return;
    lastKind = "element";
    lastTarget = list[0];
    const rects = list.map((el) => {
      const r = el.getBoundingClientRect();
      return { x: Math.round(r.x), y: Math.round(r.y), width: Math.round(r.width), height: Math.round(r.height) };
    });
    lastRect = list.length > 1 ? logic().unionRect(rects) : rects[0];
    void captureAndCompose(lastRect, list.length > 1 ? list : list[0]);
  }

  function eventInsideComposer(e) {
    // Key events from the open shadow-DOM textarea are retargeted to `host` at the
    // document listener, so inspect the composed path rather than e.target.
    return e.composedPath?.().some((n) => n?.matches?.("textarea,input,[contenteditable='true']")) || isTyping(e.target);
  }

  function onKeyDown(e) {
    if (eventInsideComposer(e)) return;
    if (e.code === "Space") {
      e.preventDefault();
      spaceDown = true;
      shadow.querySelector(".veil")?.classList.add("passthrough");
      return;
    }
    if (e.key === "Escape") {
      // First Esc clears a multi-selection; a second exits (handled by stop on empty).
      if (picked.length > 1) {
        picked = [];
        renderPickedBoxes();
        highlightCurrent();
        return;
      }
      stopAnnotation();
      return;
    }
    if (mode !== "inspect") return;
    // Arrow keys walk the DOM tree: ↑ parent, ↓ first child, ←/→ siblings.
    const map = { ArrowUp: "parent", ArrowDown: "child", ArrowLeft: "prev", ArrowRight: "next" };
    if (map[e.key]) {
      e.preventDefault();
      e.stopPropagation();
      navigateTree(map[e.key]);
    } else if (e.key === "Enter") {
      e.preventDefault();
      commitElements(picked.length ? picked : (currentEl ? [currentEl] : []));
    }
  }
  function onKeyUp(e) {
    if (e.code === "Space") {
      spaceDown = false;
      shadow.querySelector(".veil")?.classList.remove("passthrough");
    }
  }
  function isTyping(t) {
    return t && (t.tagName === "INPUT" || t.tagName === "TEXTAREA" || t.isContentEditable);
  }

  function renderBar() {
    const bar = shadow.querySelector(".bar");
    if (!bar) return;
    const hint = bar.querySelector(".hint");
    if (hint) {
      hint.textContent = mode === "inspect"
        ? i18n("annotationInspectHint", "Click an element · ↑ parent ↓ child ← → siblings · Shift+click multi-select · Enter to annotate")
        : i18n("annotationBarHint", "Drag a region · click “Pick element” for the DOM tree selector · hold Space to use the page");
    }
    const modeBtn = bar.querySelector(".mode-toggle");
    if (modeBtn) {
      modeBtn.textContent = mode === "inspect"
        ? i18n("annotationModeRegion", "Drag region")
        : i18n("annotationModeInspect", "Pick element");
      modeBtn.classList.toggle("mode-on", mode === "region");
    }
    renderPickedBoxes();
  }

  function setMode(next) {
    mode = next === "region" ? "region" : "inspect";
    setHit(null);
    setBadge("", null);
    setRegion(null);
    drag = null;
    renderBar();
  }

  function startAnnotation() {
    if (active) return;
    if (typeof chrome === "undefined" || !chrome.runtime?.id || !logic()) return;
    active = true;
    mode = "inspect";
    currentEl = null;
    picked = [];
    ensureHost();
    const veil = document.createElement("div");
    veil.className = "veil";
    shadow.appendChild(veil);

    const bar = document.createElement("div");
    bar.className = "bar";
    const hint = document.createElement("span");
    hint.className = "hint";
    bar.appendChild(hint);
    const count = document.createElement("span");
    count.className = "count";
    count.hidden = true;
    bar.appendChild(count);
    const modeBtn = document.createElement("button");
    modeBtn.type = "button";
    modeBtn.className = "ghost mode-toggle";
    // mousedown inside the bar must not start a page pick/drag.
    modeBtn.addEventListener("mousedown", (e) => e.stopPropagation());
    modeBtn.addEventListener("click", (e) => {
      e.stopPropagation();
      setMode(mode === "inspect" ? "region" : "inspect");
    });
    bar.appendChild(modeBtn);
    const cancel = document.createElement("button");
    cancel.className = "ghost";
    cancel.textContent = i18n("annotationCancel", "Exit");
    cancel.addEventListener("mousedown", (e) => e.stopPropagation());
    cancel.addEventListener("click", stopAnnotation);
    bar.appendChild(cancel);
    shadow.appendChild(bar);
    renderBar();

    document.addEventListener("mousemove", onMove, true);
    document.addEventListener("mousedown", onDown, true);
    document.addEventListener("mouseup", onUp, true);
    document.addEventListener("wheel", onWheel, { capture: true, passive: false });
    document.addEventListener("keydown", onKeyDown, true);
    document.addEventListener("keyup", onKeyUp, true);
  }

  function stopAnnotation() {
    active = false;
    document.removeEventListener("mousemove", onMove, true);
    document.removeEventListener("mousedown", onDown, true);
    document.removeEventListener("mouseup", onUp, true);
    document.removeEventListener("wheel", onWheel, { capture: true });
    document.removeEventListener("keydown", onKeyDown, true);
    document.removeEventListener("keyup", onKeyUp, true);
    currentEl = null;
    picked = [];
    drag = null;
    removeHost();
  }

  function requestScreenshot() {
    // Never block the composer on capture: captureVisibleTab can fail or, on a
    // background/CDP-driven tab, not respond. Resolve null after a short timeout.
    return new Promise((resolve) => {
      let settled = false;
      const done = (v) => { if (!settled) { settled = true; resolve(v); } };
      const timer = setTimeout(() => done(null), 2500);
      try {
        chrome.runtime.sendMessage({ type: "persona.captureScreenshot" }, (res) => {
          clearTimeout(timer);
          if (chrome.runtime.lastError || !res?.ok) done(null);
          else done(res.dataUrl);
        });
      } catch {
        clearTimeout(timer);
        done(null);
      }
    });
  }

  function loadImage(src) {
    return new Promise((resolve, reject) => {
      const img = new Image();
      img.onload = () => resolve(img);
      img.onerror = reject;
      img.src = src;
    });
  }

  // captureVisibleTab is in device pixels; scale the CSS-pixel rect by devicePixelRatio.
  async function cropScreenshot(dataUrl, rect) {
    if (!dataUrl || !rect) return null;
    try {
      const img = await loadImage(dataUrl);
      const dpr = globalThis.devicePixelRatio || 1;
      const sx = Math.max(0, Math.round(rect.x * dpr));
      const sy = Math.max(0, Math.round(rect.y * dpr));
      const sw = Math.min(img.width - sx, Math.max(1, Math.round(rect.width * dpr)));
      const sh = Math.min(img.height - sy, Math.max(1, Math.round(rect.height * dpr)));
      const canvas = document.createElement("canvas");
      canvas.width = sw;
      canvas.height = sh;
      canvas.getContext("2d").drawImage(img, sx, sy, sw, sh, 0, 0, sw, sh);
      // Cap payload size for the hub JSON image contract.
      return { mime: "image/jpeg", dataUrl: canvas.toDataURL("image/jpeg", 0.82) };
    } catch {
      return null;
    }
  }

  function base64FromDataUrl(dataUrl) {
    const i = dataUrl.indexOf(",");
    return i >= 0 ? dataUrl.slice(i + 1) : "";
  }

  async function captureAndCompose(rect, elOrList) {
    const els = Array.isArray(elOrList) ? elOrList : (elOrList ? [elOrList] : []);
    // For a single element describe with its own border rect; the union rect is only for crop/position.
    const targets = els.map((el) => logic().describeElement(el));
    const target = targets[0] || { rect };
    const kind = els.length ? "element" : "region";
    // Open the composer immediately with element/region metadata; attach the
    // cropped screenshot asynchronously so a slow/failed capture never blocks note-taking.
    const shotPromise = (async () => {
      const veil = shadow?.querySelector(".veil");
      const bar = shadow?.querySelector(".bar");
      if (veil) veil.style.visibility = "hidden";
      if (bar) bar.style.visibility = "hidden";
      await new Promise((r) => setTimeout(r, 60));
      const full = await requestScreenshot();
      const shot = await cropScreenshot(full, rect);
      if (veil) veil.style.visibility = "";
      if (bar) bar.style.visibility = "";
      return shot;
    })();
    openComposer({ target, targets, rect, kind, shot: null, shotPromise });
  }

  function openComposer({ target, targets, kind, shot, shotPromise }) {
    // Replace any prior composer.
    shadow?.querySelector(".composer")?.remove();
    const box = document.createElement("div");
    box.className = "composer";
    box.setAttribute("data-persona-role", "annotation-composer");
    const title = i18n("annotationComposerTitle", "Send annotation to Persona");
    const list = Array.isArray(targets) && targets.length ? targets : [target];
    const meta = kind === "element"
      ? (list.length > 1
        ? `${list.length} elements · ${list.map((t) => t?.path || t?.selector || t?.tag).filter(Boolean).slice(0, 3).join(" , ")}`
        : (target?.path || target?.selector || (target?.tag ? `<${target.tag}>` : "element")))
      : `region ${target?.rect?.width || 0}×${target?.rect?.height || 0}`;
    box.innerHTML = `
      <h4></h4>
      ${shot ? '<img alt="annotation crop" />' : ""}
      <div class="meta"></div>
      <textarea placeholder="${i18n("annotationPlaceholder", "Add a note about this annotation…")}"></textarea>
      <div class="err" hidden></div>
      <div class="row">
        <button type="button" class="cancel">${i18n("annotationCancel2", "Cancel")}</button>
        <button type="button" class="send">${i18n("annotationSend", "Send")}</button>
      </div>`;
    box.querySelector("h4").textContent = title;
    box.querySelector(".meta").textContent = meta;
    let resolvedShot = shot || null;
    if (resolvedShot) {
      const img = box.querySelector("img");
      if (img) img.src = resolvedShot.dataUrl;
    }
    // Attach the crop whenever capture finishes; send awaits it if still pending.
    if (shotPromise) {
      shotPromise.then((s) => {
        resolvedShot = s;
        if (s && box.isConnected && !box.querySelector("img")) {
          const img = document.createElement("img");
          img.alt = "annotation crop";
          img.src = s.dataUrl;
          box.insertBefore(img, box.querySelector(".meta"));
        }
      }).catch(() => {});
    }
    const ta = box.querySelector("textarea");
    const err = box.querySelector(".err");
    const placeNear = () => {
      const vw = innerWidth, vh = innerHeight;
      const w = 360, h = 300;
      let left = Math.min(Math.max(12, (lastRect?.x ?? vw / 2) + 12), vw - w - 12);
      let top = Math.min(Math.max(70, (lastRect?.y ?? 120) + (lastRect?.height ?? 0) + 12), vh - h - 12);
      box.style.left = `${left}px`; box.style.top = `${top}px`;
    };
    placeNear();
    shadow.appendChild(box);
    setTimeout(() => ta.focus(), 30);

    box.querySelector(".cancel").addEventListener("click", () => { box.remove(); stopAnnotation(); });
    // Idempotent retry: keep one attempt id across uncertain failures (timeout,
    // 5xx/429/network), whose response sets preserveOpId, so a manual retry sends
    // the same X-Persona-Op-Id and the hub dedupes instead of posting twice.
    let annotationAttemptId = "";
    let preserveAnnotationOpId = false;
    function makeAnnotationAttemptId() {
      if (globalThis.crypto && typeof globalThis.crypto.randomUUID === "function") {
        return `bext-${globalThis.crypto.randomUUID()}`;
      }
      return `bext-${Date.now()}-${Math.random().toString(16).slice(2, 10)}`;
    }
    box.querySelector(".send").addEventListener("click", async () => {
      const sendBtn = box.querySelector(".send");
      sendBtn.disabled = true;
      if (!(preserveAnnotationOpId && annotationAttemptId)) {
        annotationAttemptId = makeAnnotationAttemptId();
      }
      const attemptId = annotationAttemptId;
      // If the user sends before the crop resolves, wait briefly for it (it has its own timeout).
      if (!resolvedShot && shotPromise) {
        try { resolvedShot = await Promise.race([shotPromise, new Promise((r) => setTimeout(() => r(null), 2600))]); } catch { resolvedShot = null; }
      }
      const text = logic().formatAnnotationMessage({
        title: document.title, url: location.href, comment: ta.value, target, targets: list, kind,
      });
      const images = resolvedShot ? [{ mime: resolvedShot.mime, data: base64FromDataUrl(resolvedShot.dataUrl) }] : undefined;
      const res = await new Promise((resolve) => {
        try {
          chrome.runtime.sendMessage({ type: "persona.sendComment", text, images, clientMsgId: attemptId }, (r) => {
            if (chrome.runtime.lastError) resolve({ ok: false, preserveOpId: true, error: chrome.runtime.lastError.message });
            else resolve(r || { ok: false, preserveOpId: true, error: "no response" });
          });
        } catch (e) { resolve({ ok: false, preserveOpId: true, error: String(e?.message || e) }); }
      });
      if (res?.ok) {
        box.remove();
        stopAnnotation();
        // Reuse content.js toast if its host exists; otherwise transient bar text.
        try { globalThis.dispatchEvent(new CustomEvent("persona:annotation-sent")); } catch { /* noop */ }
      } else {
        // Only reuse the op id for uncertain outcomes; a definite rejection
        // (4xx/validation/auth) starts a fresh id on the next attempt.
        preserveAnnotationOpId = Boolean(res?.preserveOpId);
        sendBtn.disabled = false;
        err.hidden = false;
        err.textContent = res?.error || i18n("annotationSendFailed", "Couldn't send annotation");
      }
    });
    ta.addEventListener("keydown", (e) => {
      if ((e.metaKey || e.ctrlKey) && e.key === "Enter") box.querySelector(".send").click();
      if (e.key === "Escape") { box.remove(); stopAnnotation(); }
    });
  }

  globalThis.__personaStartAnnotation = startAnnotation;
  globalThis.__personaStopAnnotation = stopAnnotation;
})();
