// One isolated content-script world owns the drafts. No note, anchor or receipt is put in browser storage.
(() => {
  const limit = 20;
  const text = (key, args) => chrome.i18n.getMessage(key, args) || key;
  const keyOf = (target) => target ? JSON.stringify([target.hubUrl, target.machineId, target.sessionId]) : "";

  function queue() {
    let next = 0, items = [], undo = null;
    return {
      items: () => items.slice(),
      add(data, anchor, image) {
        if (items.length >= limit) return false;
        items.push({ id: ++next, data, anchor, image });
        undo = null;
        return true;
      },
      edit(id, comment) {
        items = items.map((item) => item.id === id ? { ...item, data: { ...item.data, comment } } : item);
      },
      remove(id) {
        undo = items;
        items = items.filter((item) => item.id !== id);
      },
      clear() { undo = items; items = []; },
      reset() { undo = null; items = []; },
      canUndo: () => undo !== null,
      undo() { if (undo) items = undo; undo = null; },
    };
  }

  async function request(message) {
    try { return await chrome.runtime.sendMessage(message); } catch { return null; }
  }

  function sender() {
    let attempt, sending = false;
    return {
      locked: () => Boolean(attempt) || sending,
      async send(payload, destination) {
        if (sending) return null;
        sending = true;
        try {
          const retry = Boolean(attempt);
          if (!attempt) {
            const prepared = await request({ type: "persona.prepareComment", ...payload(), target: destination });
            if (!prepared?.ok) return prepared || { ok: false, error: text("errorContextInvalidated") };
            attempt = prepared.attempt;
          }
          const result = await request({ type: "persona.submitComment", attempt, retry });
          if (result?.ok || result && !retry && !result.preserveOpId) attempt = null;
          return result || { ok: false, error: text("errorSendUncertain") };
        } finally { sending = false; }
      },
    };
  }

  let destination = null;
  let pageKey = String(Math.random());
  const listeners = new Set();
  function setDestination(value) {
    destination = value || null;
    for (const render of listeners) render();
  }

  function destinationControl() {
    const section = document.createElement("div");
    const label = document.createElement("label");
    label.textContent = text("draftSendTo") + " ";
    const list = document.createElement("select");
    const status = document.createElement("span");
    status.setAttribute("role", "status");
    label.append(list);
    section.append(label, status);
    let choices = [];
    const render = () => {
      const retained = destination && !choices.some((item) => keyOf(item) === keyOf(destination)) ? [destination] : [];
      list.replaceChildren(new Option(text("draftMain"), ""), ...[...choices, ...retained].map((item) =>
        new Option(item.label, keyOf(item))));
      list.value = keyOf(destination);
    };
    list.addEventListener("change", (event) => {
      if (!event.isTrusted) { render(); return; }
      if (list.value === "") setDestination(null);
      else {
        const picked = choices.find((item) => keyOf(item) === list.value);
        if (picked) setDestination(picked);
      }
    });
    let loaded = false;
    list.addEventListener("focus", async () => {
      if (loaded) return;
      loaded = true;
      const response = await request({ type: "persona.listDestinations" });
      if (!response?.ok) {
        status.textContent = response?.error || text("errorTargetUnavailable");
        loaded = false;
        return;
      }
      choices = response.targets;
      status.textContent = "";
      render();
    });
    render();
    listeners.add(render);
    return { section, list, dispose: () => listeners.delete(render) };
  }

  const model = queue();
  let sendBatch = sender(), host, shadow, bar, markerBox, targetControl;
  let busy = false, editing = null, notice = "", revision = 0;

  const style = `
    :host { all: initial; position: fixed; inset: 0; z-index: 2147483647; pointer-events: none; color-scheme: light dark;
      color: CanvasText; font: 14px system-ui, sans-serif; }
    [hidden] { display: none !important; }
    .bar { position: absolute; inset-inline-end: 12px; bottom: 12px; box-sizing: border-box;
      width: max-content; max-width: calc(100vw - 24px); max-height: 65vh; overflow: auto; pointer-events: auto;
      background: Canvas; border: 1px solid GrayText; border-radius: 12px; padding: 12px; box-shadow: 0 4px 16px #0003; }
    .row { display: flex; flex-wrap: wrap; align-items: center; gap: 6px; margin-block: 6px; }
    select { max-width: min(220px, 50vw); }
    button, select { font: inherit; color: inherit; min-height: 32px; }
    button.primary, .marker { background: Highlight; color: HighlightText; border: 1px solid Canvas; border-radius: 7px; }
    button:disabled { opacity: .6; }
    button:focus-visible, select:focus-visible, textarea:focus-visible { outline: 2px solid Highlight; outline-offset: 2px; }
    .marker { pointer-events: auto; position: absolute; border-radius: 50%; min-width: 28px; min-height: 28px; }
    textarea { box-sizing: border-box; display: block; width: 100%; min-height: 64px; font: inherit; margin-block: 6px; }
    .source { max-width: 350px; max-height: 90px; overflow: auto; overflow-wrap: anywhere; white-space: pre-wrap; margin: 6px 0; }
    .notice { max-width: 350px; overflow-wrap: anywhere; }
  `;

  function ensure() {
    if (host) return;
    host = document.createElement("div");
    host.setAttribute("data-persona-role", "annotation-drafts");
    shadow = host.attachShadow({ mode: "closed" });
    const sheet = document.createElement("style");
    sheet.textContent = style;
    bar = document.createElement("section");
    bar.className = "bar";
    bar.setAttribute("aria-label", text("draftTitle"));
    markerBox = document.createElement("div");
    shadow.append(sheet, markerBox, bar);
    document.documentElement.append(host);
  }

  function button(label, action, cls) {
    const element = document.createElement("button");
    element.type = "button";
    element.textContent = label;
    if (cls) element.className = cls;
    element.addEventListener("click", (event) => { if (event.isTrusted) action(); });
    return element;
  }

  function markerRects() {
    if (!markerBox || document.hidden) return;
    [...markerBox.children].forEach((element, i) => {
      const rect = model.items()[i]?.anchor?.rect?.();
      element.hidden = !rect || rect.bottom < 0 || rect.right < 0 || rect.top >= innerHeight || rect.left >= innerWidth;
      if (!element.hidden) {
        element.style.left = `${Math.max(0, rect.left - 12)}px`;
        element.style.top = `${Math.max(0, rect.top - 14)}px`;
      }
    });
  }

  function editItem(item) {
    if (busy || sendBatch.locked()) return;
    item.anchor?.visit?.();
    editing = item.id;
    render();
    bar.querySelector("textarea")?.focus();
  }

  function render() {
    const items = model.items();
    if (!host && !(items.length || model.canUndo())) return;
    ensure();
    targetControl?.dispose();
    targetControl = null;
    markerBox.replaceChildren();
    bar.replaceChildren();
    bar.hidden = !(items.length || model.canUndo());
    if (bar.hidden) return;
    const head = document.createElement("strong");
    head.textContent = text("draftHeading", [String(items.length)]);
    bar.append(head);
    const row = document.createElement("div");
    row.className = "row";
    const locked = busy || sendBatch.locked();
    items.forEach((item, index) => {
      const number = String(index + 1);
      const label = text("draftEdit", [number]);
      for (const [parent, cls] of [[row, ""], [markerBox, "marker"]]) {
        const mark = button(number, () => editItem(item), cls);
        mark.setAttribute("aria-label", label);
        mark.disabled = locked;
        parent.append(mark);
      }
    });
    bar.append(row);
    markerRects();
    const item = items.find((entry) => entry.id === editing);
    if (item && !locked) {
      const source = document.createElement("p");
      source.className = "source";
      source.textContent = item.data.selection || item.data.target?.text || item.data.target?.path || text("draftRegion");
      const input = document.createElement("textarea");
      input.value = item.data.comment || "";
      input.maxLength = 4096;
      input.setAttribute("aria-label", text("draftNote"));
      const edit = document.createElement("div");
      edit.className = "row";
      edit.append(
        button(text("draftSave"), () => { model.edit(item.id, input.value); editing = null; render(); }),
        button(text("draftRemove"), () => { model.remove(item.id); editing = null; render(); }),
        button(text("annotationCancel2"), () => { editing = null; render(); }),
      );
      bar.append(source, input, edit);
    }
    const actions = document.createElement("div");
    actions.className = "row";
    if (items.length) {
      targetControl = destinationControl();
      targetControl.list.disabled = locked;
      bar.append(targetControl.section);
      const send = button(text(busy ? "popoverSending" : locked ? "popoverRetry" : "draftSendAll"), submit, "primary");
      send.disabled = busy || editing !== null;
      actions.append(send);
      const clear = button(text("draftClear"), () => { model.clear(); editing = null; notice = ""; render(); });
      clear.disabled = locked;
      actions.append(clear);
    }
    if (model.canUndo()) {
      const undo = button(text("draftUndo"), () => { model.undo(); render(); });
      undo.disabled = locked;
      actions.append(undo);
    }
    const status = document.createElement("div");
    status.className = "notice";
    status.setAttribute("role", "status");
    status.textContent = notice;
    bar.append(actions, status);
  }

  async function submit() {
    const version = revision;
    const items = model.items();
    if (!items.length || busy) return;
    busy = true;
    notice = "";
    render();
    const submitter = sendBatch;
    const result = await submitter.send(() => ({
      title: document.title, url: location.href, batch: items.map((item) => item.data),
      images: items.flatMap((item) => item.image?.() || []).slice(0, 4),
    }), destination);
    if (version !== revision) return;
    busy = false;
    if (result?.ok) {
      model.reset();
      globalThis.dispatchEvent(new CustomEvent("persona:annotation-sent"));
    } else notice = result?.error || text("errorSendUncertain");
    render();
  }

  function reset() {
    ++revision;
    pageKey = String(Math.random());
    model.reset();
    sendBatch = sender();
    busy = false;
    editing = null;
    notice = "";
    setDestination(null);
    render();
  }

  function install() {
    globalThis.navigation?.addEventListener("currententrychange", reset);
    globalThis.addEventListener("pagehide", reset);
    globalThis.addEventListener("resize", markerRects, { passive: true });
    globalThis.addEventListener("scroll", markerRects, { passive: true, capture: true });
    chrome.runtime.onMessage.addListener((message, from, respond) => {
      if (from.id !== chrome.runtime.id) return false;
      if (message.type === "persona.captureDocument") respond({ ok: !document.hidden });
      if (message.type === "persona.getDestination") respond({ ok: true, target: destination, pageKey });
      if (message.type === "persona.setDestination") {
        if (message.pageKey !== pageKey) respond({ ok: false, error: text("errorTargetUnavailable") });
        else if (busy || sendBatch.locked()) respond({ ok: false, error: text("errorSendUncertain") });
        else { setDestination(message.target); respond({ ok: true, target: destination }); }
      }
      return false;
    });
  }

  globalThis.PersonaDrafts = {
    queue, sender, destinationControl,
    destination: () => destination,
    add(data, anchor, image) {
      if (busy || sendBatch.locked()) return text("errorSendUncertain");
      if (!model.add(data, anchor, image)) return text("errorBatchBudget");
      editing = null;
      notice = "";
      render();
      return "";
    },
    hideForCapture() {
      if (!host) return () => {};
      const current = host;
      current.style.setProperty("visibility", "hidden", "important");
      return () => current.style.removeProperty("visibility");
    },
  };
  if (globalThis.chrome?.runtime?.onMessage && globalThis.document) install();
})();
