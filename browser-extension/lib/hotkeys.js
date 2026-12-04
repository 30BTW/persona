// Pure matching for the in-page shortcut fallback. chrome.commands is the primary
// path, but some Chromium shells (e.g. Dia) do not apply manifest suggested_key
// bindings, so content scripts can optionally listen for the same chords in-page.
// Same no-ESM-export / globalThis-install convention as url-rules.js.
(function installPersonaHotkeys(root) {
  const MAC_MOD = /mac|iphone|ipad|ipod/i;

  function isMacPlatform(nav) {
    try {
      const n = nav || root.navigator;
      const plat = [n?.platform, n?.userAgentData?.platform, n?.userAgent].filter(Boolean).join(" ");
      return MAC_MOD.test(plat);
    } catch {
      return false;
    }
  }

  /** True when focus is in a field where keys must keep their native meaning. */
  function isEditableTarget(t) {
    if (!t || t.nodeType !== 1) return false;
    const tag = (t.tagName || "").toUpperCase();
    if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT") return true;
    if (t.isContentEditable) return true;
    // Shadow-DOM retargeting can hide the real field behind its host.
    try {
      const path = t.composedPath ? t.composedPath() : [];
      return path.some((n) => {
        if (!n || n.nodeType !== 1) return false;
        const pt = (n.tagName || "").toUpperCase();
        return pt === "INPUT" || pt === "TEXTAREA" || pt === "SELECT" || n.isContentEditable;
      });
    } catch {
      return false;
    }
  }

  const KEY_ALIASES = {
    command: "meta", cmd: "meta", meta: "meta", "⌘": "meta",
    control: "ctrl", ctrl: "ctrl", "⌃": "ctrl",
    option: "alt", alt: "alt", opt: "alt", "⌥": "alt",
    shift: "shift", "⇧": "shift",
  };

  /**
   * Parses a chrome.commands binding string ("⌘⇧E", "Ctrl+Shift+P", "Alt+Shift+A")
   * into {key, ctrl, meta, alt, shift}. Returns null for empty/unbound strings.
   */
  function parseShortcut(raw) {
    const s = String(raw || "").trim();
    if (!s || /not set|未设置|未設定/i.test(s)) return null;
    // Mac getAll can return glyph form with no "+": split glyphs but keep "Space"/names.
    let tokens;
    if (s.includes("+")) {
      tokens = s.split("+").map((t) => t.trim()).filter(Boolean);
    } else {
      const glyphs = ["⌘", "⇧", "⌥", "⌃"];
      tokens = [];
      let rest = s;
      for (const g of glyphs) {
        if (rest.includes(g)) { tokens.push(g); rest = rest.split(g).join(" "); }
      }
      rest.trim().split(/\s+/).filter(Boolean).forEach((t) => tokens.push(t));
    }
    const out = { key: "", ctrl: false, meta: false, alt: false, shift: false };
    for (const tok0 of tokens) {
      const tok = tok0.toLowerCase();
      if (KEY_ALIASES[tok]) {
        out[KEY_ALIASES[tok]] = true;
      } else if (/^[a-z0-9]$/.test(tok)) {
        out.key = tok;
      } else if (tok === "space") {
        out.key = " ";
      } else {
        // Named keys (F keys, arrows) compared by lower-cased event.key.
        out.key = tok;
      }
    }
    return out.key ? out : null;
  }

  function matchesBinding(event, b) {
    const key = String(event.key || "").toLowerCase();
    if (!b || key !== b.key) return false;
    for (const m of ["ctrl", "meta", "alt", "shift"]) {
      if (Boolean(event[`${m}Key`]) !== Boolean(b[m])) return false;
    }
    return true;
  }

  // Platform defaults used only when no real chrome.commands binding is readable.
  // E avoids Ctrl/Cmd+Shift+A, which Chromium reserves for tab search.
  function defaultBindings(mac) {
    return {
      annotate: mac ? { key: "e", meta: true, shift: true, ctrl: false, alt: false }
                    : { key: "e", ctrl: true, shift: true, meta: false, alt: false },
      toggle: mac ? { key: "p", meta: true, shift: true, ctrl: false, alt: false }
                  : { key: "p", ctrl: true, shift: true, meta: false, alt: false },
    };
  }

  /**
   * Maps a keyboard event to "annotate" | "toggle" | null.
   * bindings: parsed parseShortcut() objects, or legacy {key} entries resolved
   * with the platform primary modifier (Cmd on Mac / Ctrl elsewhere).
   */
  function resolveHotkeyAction(event, opts = {}) {
    if (!event) return null;
    if (opts.enabled === false) return null;
    if (isEditableTarget(event.target) || isEditableTarget(event)) return null;
    const mac = typeof opts.isMac === "boolean" ? opts.isMac : isMacPlatform();
    const bindings = opts.bindings || { annotate: { key: "e" }, toggle: { key: "p" } };
    for (const action of ["annotate", "toggle"]) {
      const b = bindings[action];
      if (!b) continue;
      if (b.ctrl !== undefined || b.meta !== undefined || b.alt !== undefined) {
        if (matchesBinding(event, b)) return action;
        continue;
      }
      // Legacy shorthand: exact key + Shift + platform primary, no Alt/other primary.
      if (event.altKey || !event.shiftKey) continue;
      const primary = mac ? event.metaKey : event.ctrlKey;
      const otherPrimary = mac ? event.ctrlKey : event.metaKey;
      if (primary && !otherPrimary && String(event.key || "").toLowerCase() === b.key) return action;
    }
    return null;
  }

  root.PersonaHotkeys = { isMacPlatform, isEditableTarget, parseShortcut, matchesBinding, defaultBindings, resolveHotkeyAction };
})(typeof globalThis !== "undefined" ? globalThis : this);
