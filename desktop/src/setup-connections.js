(() => {
  const setup = window.desktopSetup;
  const panel = document.querySelector("#connection-settings");
  const status = document.querySelector("#connection-status");
  const statusDot = document.querySelector("#connection-status-dot");
  const members = document.querySelector("#connection-members");
  const list = document.querySelector("#connection-addresses");
  const testForm = document.querySelector("#connection-test");
  const testButton = document.querySelector("#connection-test-submit");
  const form = document.querySelector("#connection-add");
  const urlField = document.querySelector("#connection-url");
  const pinField = document.querySelector("#connection-pin");
  const pinWrap = document.querySelector("#connection-pin-wrap");
  const addButton = document.querySelector("#connection-add-submit");
  const feedback = document.querySelector("#connection-feedback");
  const icons = { up: "M6 15l6-6 6 6", down: "M6 9l6 6 6-6", remove: "M18 6L6 18M6 6l12 12" };
  const probeKeys = { unreachable: "connection_unreachable", tls_error: "connection_untrusted", not_your_hub: "connection_other_hub" };

  let words = {};
  let snapshot;
  let working = false;
  let focusedKey;

  const t = (key, variables = {}) => (words[key] || key).replace(/\{(\w+)\}/g, (_, name) => variables[name] ?? "");

  const label = url => {
    const { protocol, host, pathname } = new URL(url);
    return `${protocol === "http:" ? "http://" : ""}${host}${pathname === "/" ? "" : pathname.replace(/\/$/, "")}`;
  };

  function element(tag, className, text) {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined) node.textContent = text;
    return node;
  }

  function editButton(entry, action, className, name, disabled = false) {
    const button = element("button", className);
    button.type = "submit";
    button.name = action;
    button.value = entry.url;
    button.disabled = disabled || working;
    button.dataset.key = `${action} ${entry.url}`;
    button.setAttribute("aria-label", name);
    return button;
  }

  function iconButton(entry, action, disabled) {
    const name = t(`connection_${action}`, { address: label(entry.url) });
    const button = editButton(entry, action, "icon-btn", name, disabled);
    button.title = name;
    const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
    svg.setAttribute("class", "ui-icon ui-icon--xs");
    svg.setAttribute("viewBox", "0 0 24 24");
    svg.setAttribute("aria-hidden", "true");
    const path = document.createElementNS("http://www.w3.org/2000/svg", "path");
    path.setAttribute("d", icons[action]);
    svg.append(path);
    button.append(svg);
    return button;
  }

  function enabledSwitch(entry) {
    const wrap = element("label", "switch");
    const input = element("input");
    input.type = "checkbox";
    input.setAttribute("role", "switch");
    input.setAttribute("aria-label", t("connection_enabled", { address: label(entry.url) }));
    input.dataset.key = `enabled ${entry.url}`;
    input.checked = entry.enabled;
    input.disabled = working || entry.inUse;
    input.addEventListener("change", () => void edit({ action: input.checked ? "enable" : "disable", url: entry.url }));
    const track = element("span", "switch-track");
    track.append(element("span", "switch-thumb"));
    wrap.append(input, track);
    return wrap;
  }

  function addressState(entry) {
    if (entry.probe) return entry.probe.outcome === "answers" ? t("connection_ms", { ms: entry.probe.rttMs }) : t(probeKeys[entry.probe.outcome]);
    if (entry.offline) return t("connection_offline");
    return entry.inUse ? "" : t("connection_not_tested");
  }

  function addressRow(entry, index, count) {
    const row = element("li", "address-row");
    row.classList.toggle("is-disabled", !entry.enabled);
    const answers = entry.probe ? entry.probe.outcome === "answers" : entry.inUse;
    const dot = element("span", `status-dot status-dot--${answers ? "ok" : entry.probe ? "warn" : "muted"}`);
    dot.setAttribute("aria-hidden", "true");
    const copy = element("div", "address-copy");
    const meta = element("div", "address-meta");
    if (entry.inUse) meta.append(element("span", "status-pill status-pill--ok", t("connection_in_use")));
    meta.append(element("span", "address-tag", entry.memberName
      ? t("connection_through", { name: entry.memberName })
      : t(`connection_source_${entry.source}`)));
    if (entry.pinned) meta.append(element("span", "address-tag", t(entry.rotating ? "connection_pinned_next" : "connection_pinned")));
    const state = addressState(entry);
    if (state) meta.append(element("span", "address-state", state));
    copy.append(element("code", "address-url", label(entry.url)), meta);
    const actions = element("div", "address-actions");
    const edits = element("form", "address-actions");
    if (!entry.inUse && entry.enabled) {
      const use = editButton(entry, "use", "btn btn-secondary btn-sm", t("connection_use_address", { address: label(entry.url) }));
      use.textContent = t("connection_use");
      edits.append(use);
    }
    if (count > 1) edits.append(iconButton(entry, "up", index === 0), iconButton(entry, "down", index === count - 1));
    if (entry.removable) edits.append(iconButton(entry, "remove", false));
    actions.append(edits);
    if (count > 1) actions.append(enabledSwitch(entry));
    row.append(dot, copy, actions);
    return row;
  }

  function render() {
    panel.hidden = !snapshot;
    if (!snapshot) return;
    const active = document.activeElement;
    if (active !== document.body) focusedKey = active?.dataset?.key;
    status.textContent = snapshot.inUse ? t("connection_using", { address: label(snapshot.inUse) }) : t("connection_disconnected");
    statusDot.className = `status-dot status-dot--${snapshot.inUse ? "ok" : "warn"}`;
    members.hidden = snapshot.members.length === 0;
    members.replaceChildren(...snapshot.members.map(member => {
      const chip = element("li", "member-chip");
      const dot = element("span", `status-dot status-dot--${member.online ? "ok" : "muted"}`);
      dot.setAttribute("aria-hidden", "true");
      chip.append(dot, element("span", "", t(member.online ? "connection_member_online" : "connection_member_offline", { name: member.name })));
      return chip;
    }));
    const { addresses } = snapshot;
    list.replaceChildren(...addresses.map((entry, index) => addressRow(entry, index, addresses.length)));
    testButton.value = t("connection_test");
    testButton.disabled = working;
    addButton.value = t("connection_add");
    addButton.disabled = working;
    if (focusedKey) [...list.querySelectorAll("[data-key]")].find(node => node.dataset.key === focusedKey)?.focus();
    if (!working) focusedKey = undefined;
  }

  function report(message, tone) {
    feedback.hidden = !message;
    feedback.textContent = message;
    feedback.className = `feedback-banner${tone ? ` feedback-banner--${tone}` : ""}`;
  }

  async function refresh() {
    snapshot = await setup.getConnection().catch(() => undefined);
    render();
  }

  async function run(pending, work) {
    if (working) return;
    working = true;
    report(pending, "");
    render();
    try {
      await work();
    } catch {
      report(t("generic_error"), "error");
    } finally {
      working = false;
      await refresh();
    }
  }

  const edit = change => run(change.action === "use" ? t("connection_switching") : "", async () => {
    const result = await setup.editConnection(change);
    if (!result.ok) report(t(`connection_error_${result.error}`), "error");
    else report(change.action === "use" ? t("connection_switched") : "", "ok");
  });

  testForm.addEventListener("submit", event => {
    event.preventDefault();
    void run(t("connection_testing"), async () => {
      const tested = await setup.testConnection();
      const reachable = tested?.addresses.filter(entry => entry.probe?.outcome === "answers").length ?? 0;
      report(t("connection_tested", { reachable, total: tested?.addresses.length ?? 0 }), reachable > 0 ? "ok" : "error");
    });
  });

  list.addEventListener("submit", event => {
    event.preventDefault();
    void edit({ action: event.submitter.name, url: event.submitter.value });
  });

  form.addEventListener("submit", event => {
    event.preventDefault();
    const url = urlField.value.trim();
    if (!url) { urlField.focus(); return; }
    const pin = pinField.value.trim();
    void run(t("connection_adding"), async () => {
      const result = await setup.editConnection({ action: "add", url, ...(pin ? { pin } : {}) });
      if (!result.ok) {
        report(t(`connection_error_${result.error}`), "error");
        if (result.error === "pin") pinWrap.open = true;
        return;
      }
      urlField.value = "";
      pinField.value = "";
      report(t("connection_added"), "ok");
    });
  });

  setup.onConnectionChange(() => { if (!working) void refresh(); });
  void setup.getHub().then(hub => {
    words = hub?.strings || {};
    return refresh();
  }).catch(() => {});
})();
