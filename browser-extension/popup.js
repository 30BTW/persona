import {
  buildAuthorizeBrowserUrl,
  checkHubHealth,
  confirmBrowserLogin,
  HubRequestError,
  normalizeHubUrl,
  pollBrowserLogin,
  revokeDeviceCredential,
  startBrowserLogin,
} from "./lib/hub-client.js";
import { renderQrSvg } from "./lib/qr-render.js";
// Side-effect module: installs globalThis.PersonaUrlRules (classic + ESM shared).
import "./lib/url-rules.js";

const { appendRule, hostRuleForUrl, parseRules, removeRule } = globalThis.PersonaUrlRules;
import {
  clearPairing,
  clearPendingPairing,
  readPendingPairing,
  readState,
  saveHubUrl,
  savePairing,
  savePendingPairing,
  saveShowSelectionButton,
  saveAnnotateEnabled,
  saveInPageHotkeys,
  saveUrlRules,
} from "./lib/storage.js";

function msg(key, substitutions) {
  try {
    return chrome.i18n.getMessage(key, substitutions) || key;
  } catch {
    return key;
  }
}

function applyI18n() {
  for (const el of document.querySelectorAll("[data-i18n]")) {
    const key = el.getAttribute("data-i18n");
    if (key) el.textContent = msg(key);
  }
  const urlInput = document.getElementById("hub-url-input");
  if (urlInput) urlInput.placeholder = msg("popupServerPlaceholder");
}

const viewSetup = document.getElementById("view-setup");
const viewQr = document.getElementById("view-qr");
const viewConnected = document.getElementById("view-connected");
const connectedBadge = document.getElementById("connected-badge");

const connectForm = document.getElementById("connect-form");
const hubUrlInput = document.getElementById("hub-url-input");
const setupError = document.getElementById("setup-error");
const webAuthSetupBtn = document.getElementById("web-auth-setup-btn");
const connectBtn = document.getElementById("connect-btn");

const qrBox = document.getElementById("qr-box");
const confirmForm = document.getElementById("confirm-form");
const confirmNumber = document.getElementById("confirm-number");
const confirmBtn = document.getElementById("confirm-btn");
const qrStatus = document.getElementById("qr-status");
const qrError = document.getElementById("qr-error");
const qrWebAuthBtn = document.getElementById("qr-web-auth-btn");
const qrBackBtn = document.getElementById("qr-back-btn");
const qrRefreshBtn = document.getElementById("qr-refresh-btn");

const hubNameEl = document.getElementById("hub-name");
const hubUrlDisplay = document.getElementById("hub-url-display");
const toggleSelectionBtn = document.getElementById("toggle-selection-btn");
const urlRulesMode = document.getElementById("url-rules-mode");
const urlRulesList = document.getElementById("url-rules-list");
const urlRulesSaved = document.getElementById("url-rules-saved");
const urlRulesChips = document.getElementById("url-rules-chips");
const urlRulesEmpty = document.getElementById("url-rules-empty");
const urlRuleCurrentSiteBtn = document.getElementById("url-rule-current-site");
const shortcutToggleKeys = document.getElementById("shortcut-toggle-keys");
const shortcutAnnotateKeys = document.getElementById("shortcut-annotate-keys");
const shortcutsSettingsBtn = document.getElementById("shortcuts-settings-btn");
const toggleAnnotateBtn = document.getElementById("toggle-annotate-btn");
const toggleInPageHotkeys = document.getElementById("toggle-inpage-hotkeys");
const pickElementBtn = document.getElementById("pick-element-btn");
const pickElementStatus = document.getElementById("pick-element-status");
const pickElementStatusText = document.getElementById("pick-element-status-text");
const pickElementRetry = document.getElementById("pick-element-retry");
const openPersonaBtn = document.getElementById("open-persona-btn");
const signOutBtn = document.getElementById("signout-btn");
const connectedActions = document.getElementById("connected-actions");
const signOutConfirm = document.getElementById("signout-confirm");
const signOutMessage = document.getElementById("signout-message");
const signOutCancelBtn = document.getElementById("signout-cancel-btn");
const signOutYesBtn = document.getElementById("signout-yes-btn");

let state = null;
let activeChallenge = null;
let activeHubMeta = null;
let pollTimer = null;
let flowSeq = 0;
let forceLocalSignOut = false;

function stopPolling() {
  clearTimeout(pollTimer);
  pollTimer = null;
}

function showView(name) {
  viewSetup.hidden = name !== "setup";
  viewQr.hidden = name !== "qr";
  viewConnected.hidden = name !== "connected";
  connectedBadge.hidden = name !== "connected";
}

function showSetupError(text) {
  setupError.textContent = text;
  setupError.hidden = !text;
}

function showQrError(text) {
  qrError.textContent = text;
  qrError.hidden = !text;
}

function setSetupBusy(busy, mode = "qr") {
  connectBtn.disabled = busy;
  webAuthSetupBtn.disabled = busy;
  connectBtn.textContent = busy && mode === "qr" ? msg("popupConnecting") : msg("popupConnectButton");
  webAuthSetupBtn.textContent = busy && mode === "web" ? msg("popupConnecting") : msg("popupWebAuthButton");
}

function renderRuleChips(rulesText) {
  const rules = parseRules(rulesText);
  urlRulesChips.textContent = "";
  urlRulesEmpty.hidden = rules.length > 0;
  for (const rule of rules) {
    const li = document.createElement("li");
    li.className = "url-rule-chip";
    const code = document.createElement("code");
    code.textContent = rule;
    const del = document.createElement("button");
    del.type = "button";
    del.className = "url-rule-remove";
    del.setAttribute("aria-label", `${msg("urlRulesRemoveRule")}: ${rule}`);
    del.textContent = "×";
    del.addEventListener("click", async () => {
      const next = removeRule(urlRulesList.value, rule);
      urlRulesList.value = next;
      await saveUrlRules({ rulesText: next });
      renderRuleChips(next);
      flashUrlRulesSaved();
    });
    li.append(code, del);
    urlRulesChips.appendChild(li);
  }
}

function renderConnected(current) {
  stopPolling();
  state = current;
  hubNameEl.textContent = current.hubName || current.hubUrl;
  hubUrlDisplay.textContent = current.hubUrl;
  toggleSelectionBtn.checked = current.showSelectionButton;
  if (toggleAnnotateBtn) toggleAnnotateBtn.checked = current.annotateEnabled !== false;
  if (toggleInPageHotkeys) toggleInPageHotkeys.checked = current.inPageHotkeys !== false;
  setPickerCtaEnabled(current.annotateEnabled !== false);
  urlRulesMode.value = current.urlRulesMode === "whitelist" ? "whitelist" : "blacklist";
  if (document.activeElement !== urlRulesList) {
    urlRulesList.value = current.urlRules || "";
  }
  renderRuleChips(current.urlRules || "");
  refreshCurrentSiteButton();
  void refreshAnnotationDestination();
  refreshShortcutLabel();
  forceLocalSignOut = false;
  signOutConfirm.hidden = true;
  connectedActions.hidden = false;
  showView("connected");
}

const annotationDestination = document.getElementById("annotation-destination");
const annotationDestinationStatus = document.getElementById("annotation-destination-status");
let annotationDestinationVersion = 0;

async function refreshAnnotationDestination() {
  const version = ++annotationDestinationVersion;
  annotationDestination.onchange = null;
  let targets;
  try {
    const [tab] = await chrome.tabs.query({ currentWindow: true, active: true });
    if (!tab?.id || !/^https?:/.test(tab.url || "")) return;
    const current = await chrome.tabs.sendMessage(tab.id, { type: "persona.getDestination" });
    if (!current?.ok || version !== annotationDestinationVersion) return;
    let selected = current.target;
    const key = (target) => target ? JSON.stringify([target.hubUrl, target.machineId, target.sessionId]) : "";
    const render = () => {
      const retained = selected && !targets?.some((item) => key(item) === key(selected)) ? [selected] : [];
      annotationDestination.replaceChildren(new Option(msg("draftMain"), ""), ...[...(targets || []), ...retained].map((item) =>
        new Option(item.label, key(item))));
      annotationDestination.value = key(selected);
    };
    render();
    let loading = false;
    const load = async () => {
      if (targets || loading) return;
      loading = true;
      try {
        const result = await chrome.runtime.sendMessage({ type: "persona.listDestinations" });
        if (version !== annotationDestinationVersion) return;
        if (!result?.ok) { annotationDestinationStatus.textContent = result?.error || msg("errorTargetUnavailable"); return; }
        targets = result.targets;
        annotationDestinationStatus.textContent = "";
        render();
      } catch { annotationDestinationStatus.textContent = msg("errorTargetUnavailable"); }
      finally { loading = false; }
    };
    annotationDestination.disabled = false;
    annotationDestination.onfocus = load;
    annotationDestination.onchange = async () => {
      const value = annotationDestination.value;
      const target = value ? targets?.find((item) => key(item) === value) : null;
      if (value && !target) { render(); return; }
      annotationDestination.disabled = true;
      try {
        const reply = await chrome.tabs.sendMessage(tab.id, { type: "persona.setDestination", pageKey: current.pageKey, target });
        if (!reply?.ok) annotationDestinationStatus.textContent = reply?.error || msg("errorTargetUnavailable");
        else { selected = reply.target; annotationDestinationStatus.textContent = ""; }
      } catch { annotationDestinationStatus.textContent = msg("errorTargetUnavailable"); }
      finally { render(); annotationDestination.disabled = false; }
    };
  } catch { /* No content script in this tab. Keep the selector disabled. */ }
}

function refreshCurrentSiteButton() {
  if (!urlRuleCurrentSiteBtn || typeof chrome === "undefined" || !chrome.tabs?.query) return;
  chrome.tabs.query({ active: true, currentWindow: true }, (tabs) => {
    if (chrome.runtime?.lastError) return;
    const host = hostRuleForUrl(tabs?.[0]?.url || "");
    if (host) {
      urlRuleCurrentSiteBtn.hidden = false;
      urlRuleCurrentSiteBtn.dataset.host = host;
      urlRuleCurrentSiteBtn.textContent = `${msg("urlRulesDisableCurrentSite")} (${host})`;
    } else {
      urlRuleCurrentSiteBtn.hidden = true;
    }
  });
}

function refreshShortcutLabel() {
  if (typeof chrome === "undefined" || !chrome.commands?.getAll) return;
  const isMac = /mac|iphone|ipad/i.test(navigator.platform || navigator.userAgent || "");
  const fallbackKey = (name) => {
    if (name === "toggle-persona") return isMac ? "⌘⇧P" : "Ctrl+Shift+P";
    return isMac ? "⌘⇧E" : "Ctrl+Shift+E";
  };
  chrome.commands.getAll((commands) => {
    if (chrome.runtime?.lastError || !Array.isArray(commands)) return;
    // When the browser bound the command, show its real binding. When unbound
    // (CDP test installs, Dia not applying suggested_key), the in-page fallback
    // still listens for the default chord, so show that with a "fallback" style
    // rather than an alarming "Not set".
    const bindKey = (el, name) => {
      if (!el) return;
      const cmd = commands.find((c) => c.name === name);
      if (cmd?.shortcut) {
        el.textContent = cmd.shortcut;
        el.classList.remove("is-unset", "is-fallback");
        el.title = "";
      } else {
        el.textContent = fallbackKey(name);
        el.classList.add("is-fallback");
        el.classList.remove("is-unset");
        el.title = msg("popupShortcutFallbackTitle", "Browser command unbound; Persona listens for this chord directly on web pages. Click Change shortcuts to bind it globally.");
      }
    };
    bindKey(shortcutToggleKeys, "toggle-persona");
    bindKey(shortcutAnnotateKeys, "annotate-page");
  });
}

if (shortcutsSettingsBtn) {
  shortcutsSettingsBtn.addEventListener("click", () => {
    // Chrome exposes no API to rebind directly; this opens the shortcuts settings page.
    const url = "chrome://extensions/shortcuts";
    if (chrome.tabs?.create) chrome.tabs.create({ url });
    else window.open(url, "_blank", "noopener");
  });
}

function prefillFromActivePersonaTab(current) {
  if (current.hubUrl || typeof chrome === "undefined" || !chrome.tabs?.query) return;
  chrome.tabs.query({ active: true, currentWindow: true }, (tabs) => {
    if (chrome.runtime?.lastError || hubUrlInput.value.trim()) return;
    const tab = tabs?.[0];
    if (!tab?.url || !/Persona/i.test(tab.title || "")) return;
    try {
      const u = new URL(tab.url);
      if (u.protocol === "http:" || u.protocol === "https:") {
        hubUrlInput.value = u.origin;
      }
    } catch {
      // ignore invalid active tab URLs
    }
  });
}

function renderSetup(current) {
  stopPolling();
  state = current;
  hubUrlInput.value = current.hubUrl || "";
  showSetupError("");
  setSetupBusy(false);
  showView("setup");
  prefillFromActivePersonaTab(current);
}

function renderChallengeView(challenge, { statusText = msg("popupQrHint") } = {}) {
  const rows = challenge?.qr?.rows || [];
  if (rows.length > 0) {
    qrBox.innerHTML = renderQrSvg(rows, {
      size: 184,
      label: msg("popupQrTitle"),
    });
    qrBox.hidden = false;
  } else {
    qrBox.hidden = true;
  }
  confirmForm.hidden = true;
  confirmNumber.value = "";
  confirmBtn.disabled = true;
  confirmBtn.textContent = msg("popupQrConfirm");
  qrWebAuthBtn.hidden = false;
  qrStatus.textContent = statusText;
  showQrError("");
  showView("qr");
}

function openWebAuthTab(hubUrl, requestId) {
  const authUrl = buildAuthorizeBrowserUrl(hubUrl, requestId);
  if (!authUrl || typeof chrome === "undefined" || !chrome.tabs?.create) return;
  chrome.tabs.create({ url: authUrl });
}

async function completeSignIn(credential) {
  stopPolling();
  const hubUrl = activeHubMeta?.hubUrl || state?.hubUrl || "";
  const hubName = activeHubMeta?.hubName || "";
  await savePairing({
    hubUrl,
    hubName,
    token: credential.token,
    deviceId: credential.id,
  });
  activeChallenge = null;
  const updated = await readState();
  renderConnected(updated);
}

async function pollOnce(seq) {
  if (seq !== flowSeq || !activeChallenge || !activeHubMeta) return;
  try {
    const res = await pollBrowserLogin(activeHubMeta.hubUrl, {
      id: activeChallenge.id,
      secret: activeChallenge.secret,
    });
    if (seq !== flowSeq) return;

    if (res.state === "approved" && res.token && res.id) {
      await completeSignIn(res);
      return;
    }
    if (res.state === "scanned") {
      qrStatus.textContent = msg("popupQrScanned");
      schedulePoll(seq);
      return;
    }
    if (res.state === "confirm") {
      qrBox.hidden = true;
      qrWebAuthBtn.hidden = true;
      confirmForm.hidden = false;
      qrStatus.textContent = "";
      confirmNumber.focus();
      schedulePoll(seq);
      return;
    }
    if (res.state === "denied") {
      await clearPendingPairing();
      qrBox.hidden = true;
      qrWebAuthBtn.hidden = true;
      confirmForm.hidden = true;
      qrStatus.textContent = "";
      showQrError(msg("popupQrDenied"));
      return;
    }
    if (res.state === "voided") {
      await clearPendingPairing();
      qrBox.hidden = true;
      qrWebAuthBtn.hidden = true;
      confirmForm.hidden = true;
      qrStatus.textContent = "";
      showQrError(msg("popupQrVoided"));
      return;
    }
    schedulePoll(seq);
  } catch (err) {
    if (seq !== flowSeq) return;
    if (err instanceof HubRequestError && err.status === 410) {
      await clearPendingPairing();
      qrBox.hidden = true;
      qrWebAuthBtn.hidden = true;
      confirmForm.hidden = true;
      qrStatus.textContent = "";
      showQrError(msg("popupQrExpired"));
      return;
    }
    // Transient network hiccup: keep polling until expiry or user cancels.
    schedulePoll(seq);
  }
}

function schedulePoll(seq) {
  stopPolling();
  pollTimer = setTimeout(() => {
    void pollOnce(seq);
  }, 1500);
}

async function beginAuthFlow(rawUrl, { openWebAuth = false } = {}) {
  const normalized = normalizeHubUrl(rawUrl);
  if (!normalized) {
    showSetupError(msg("popupErrorBadUrl"));
    return;
  }

  const seq = ++flowSeq;
  stopPolling();
  showSetupError("");
  setSetupBusy(true, openWebAuth ? "web" : "qr");

  try {
    const health = await checkHubHealth(normalized);
    if (seq !== flowSeq) return;
    if (!health.supportsBrowserQrLogin) {
      setSetupBusy(false);
      showSetupError(msg("popupErrorNoQrSupport"));
      return;
    }

    await saveHubUrl(health.hubUrl);
    activeHubMeta = health;
    const latest = await readState();
    const challenge = await startBrowserLogin(health.hubUrl, {
      name: msg("popupDeviceName"),
      replaces: latest.unrevokedDeviceId || "",
    });
    if (seq !== flowSeq) return;

    activeChallenge = challenge;
    // Keep secret exclusively inside extension storage; only the public request id goes into the Web URL.
    await savePendingPairing({
      hubUrl: health.hubUrl,
      hubName: health.hubName,
      id: challenge.id,
      secret: challenge.secret,
      qr: challenge.qr || null,
      expiresAt: challenge.expires_at || "",
    });
    if (seq !== flowSeq) return;

    setSetupBusy(false);
    renderChallengeView(challenge, {
      statusText: openWebAuth ? msg("popupWebAuthWaiting") : msg("popupQrHint"),
    });
    schedulePoll(seq);
    if (openWebAuth) {
      openWebAuthTab(health.hubUrl, challenge.id);
    }
  } catch (err) {
    if (seq !== flowSeq) return;
    setSetupBusy(false);
    showSetupError(err?.message || "Connection failed");
  }
}

connectForm.addEventListener("submit", (e) => {
  e.preventDefault();
  void beginAuthFlow(hubUrlInput.value, { openWebAuth: false });
});

webAuthSetupBtn.addEventListener("click", () => {
  void beginAuthFlow(hubUrlInput.value, { openWebAuth: true });
});

qrWebAuthBtn.addEventListener("click", () => {
  if (!activeChallenge || !activeHubMeta) return;
  qrStatus.textContent = msg("popupWebAuthWaiting");
  openWebAuthTab(activeHubMeta.hubUrl, activeChallenge.id);
});

qrBackBtn.addEventListener("click", async () => {
  flowSeq++;
  stopPolling();
  activeChallenge = null;
  await clearPendingPairing();
  renderSetup(await readState());
});

qrRefreshBtn.addEventListener("click", () => {
  void beginAuthFlow(activeHubMeta?.hubUrl || hubUrlInput.value, { openWebAuth: false });
});

confirmNumber.addEventListener("input", () => {
  confirmNumber.value = confirmNumber.value.replace(/\D/g, "").slice(0, 2);
  confirmBtn.disabled = confirmNumber.value.length !== 2;
});

confirmForm.addEventListener("submit", async (e) => {
  e.preventDefault();
  if (!activeChallenge || !activeHubMeta || confirmNumber.value.length !== 2) return;
  const seq = flowSeq;
  confirmBtn.disabled = true;
  confirmBtn.textContent = msg("popupQrConfirming");
  showQrError("");
  try {
    const res = await confirmBrowserLogin(activeHubMeta.hubUrl, {
      id: activeChallenge.id,
      secret: activeChallenge.secret,
      number: confirmNumber.value,
    });
    if (seq !== flowSeq) return;
    if (res.state === "approved" && res.token && res.id) {
      await completeSignIn(res);
      return;
    }
    confirmBtn.disabled = false;
    confirmBtn.textContent = msg("popupQrConfirm");
  } catch (err) {
    if (seq !== flowSeq) return;
    confirmBtn.disabled = false;
    confirmBtn.textContent = msg("popupQrConfirm");
    if (err instanceof HubRequestError && err.state === "voided") {
      stopPolling();
      await clearPendingPairing();
      confirmForm.hidden = true;
      qrWebAuthBtn.hidden = true;
      showQrError(msg("popupQrVoided"));
      return;
    }
    if (err instanceof HubRequestError && err.status === 410) {
      stopPolling();
      await clearPendingPairing();
      confirmForm.hidden = true;
      qrWebAuthBtn.hidden = true;
      showQrError(msg("popupQrExpired"));
      return;
    }
    showQrError(err?.message || "Confirmation failed");
  }
});

toggleSelectionBtn.addEventListener("change", async () => {
  await saveShowSelectionButton(toggleSelectionBtn.checked);
});

if (toggleAnnotateBtn) {
  toggleAnnotateBtn.addEventListener("change", async () => {
    await saveAnnotateEnabled(toggleAnnotateBtn.checked);
    setPickerCtaEnabled(toggleAnnotateBtn.checked);
    if (toggleAnnotateBtn.checked) hidePickerStatus();
  });
}

if (toggleInPageHotkeys) {
  toggleInPageHotkeys.addEventListener("change", async () => {
    await saveInPageHotkeys(toggleInPageHotkeys.checked);
  });
}

// Primary no-shortcut entry: tell the active tab to open the tree picker.
// Failures must stay visible: closing the popup on an undelivered message (a
// tab whose content script lost context after reload, chrome:// pages, a gate)
// produced the "button closes the popup and nothing happens" report on Dia.
let pickerTargetTabId = null;

// Keep the CTA clickable while "off" (aria-disabled, not the native disabled
// property): a natively disabled button fires no click, so the inline
// "turn the switch on first" guidance was unreachable and the control looked
// dead — the exact silent-failure class this CTA was reworked to remove.
function setPickerCtaEnabled(on) {
  if (!pickElementBtn) return;
  pickElementBtn.classList.toggle("is-off", !on);
  pickElementBtn.setAttribute("aria-disabled", on ? "false" : "true");
  pickElementBtn.removeAttribute("disabled");
  pickElementBtn.tabIndex = 0;
}

function showPickerStatus(messageKey, fallback, { retry = false, focusToggle = false } = {}) {
  if (!pickElementStatus || !pickElementStatusText) return;
  pickElementStatusText.textContent = msg(messageKey, fallback);
  pickElementStatus.hidden = false;
  if (pickElementRetry) pickElementRetry.hidden = !retry;
  if (focusToggle && toggleAnnotateBtn) {
    try {
      toggleAnnotateBtn.focus();
      // Briefly pulse the row so the user sees which switch to turn on.
      const row = toggleAnnotateBtn.closest(".toggle-row");
      if (row) {
        row.classList.remove("row-attention");
        // Restart the CSS animation even on repeat clicks.
        void row.offsetWidth;
        row.classList.add("row-attention");
      }
    } catch { /* focus is best-effort */ }
  }
}

function hidePickerStatus() {
  if (pickElementStatus) pickElementStatus.hidden = true;
  if (pickElementRetry) pickElementRetry.hidden = true;
}

function sendPickerStart(tabId, attempt = 0) {
  chrome.tabs.sendMessage(tabId, { type: "persona.startAnnotationFromPopup" }, (res) => {
    const err = chrome.runtime?.lastError;
    if (err || !res) {
      // Right after a reload the content script is not listening yet; retry briefly.
      if (attempt < 12) {
        setTimeout(() => sendPickerStart(tabId, attempt + 1), 250);
        return;
      }
      showPickerStatus(
        "popupPickElementStaleHint",
        "This page needs a refresh before Persona can start. Reload it and try again.",
        { retry: true },
      );
      return;
    }
    if (res.ok) {
      hidePickerStatus();
      window.close();
      return;
    }
    if (res.reason === "url-blocked") {
      showPickerStatus("popupPickElementBlockedSite", "Persona is turned off on this site.");
    } else if (res.reason === "disabled") {
      // The popup switch and content can disagree only transiently; make sure the
      // inline switch reflects the off state, then point the user at it.
      if (toggleAnnotateBtn) toggleAnnotateBtn.checked = false;
      setPickerCtaEnabled(false);
      showPickerStatus(
        "popupPickElementDisabledHint",
        "Turn on “Element picker & annotation” below first.",
        { focusToggle: true },
      );
    } else {
      showPickerStatus(
        "popupPickElementStaleHint",
        "This page needs a refresh before Persona can start. Reload it and try again.",
        { retry: true },
      );
    }
  });
}

function launchPickerForActiveTab() {
  hidePickerStatus();
  // aria-disabled CTA is still clickable: explain and point at the switch
  // instead of swallowing the click (a native-disabled button cannot do this).
  if (toggleAnnotateBtn && !toggleAnnotateBtn.checked) {
    showPickerStatus(
      "popupPickElementDisabledHint",
      "Turn on “Element picker & annotation” below first.",
      { focusToggle: true },
    );
    return;
  }
  try {
    chrome.tabs.query({ active: true, currentWindow: true }, (tabs) => {
      const tab = tabs?.[0];
      if (!tab?.id) {
        showPickerStatus("popupPickElementNoTab", "No active web page found.");
        return;
      }
      if (!/^https?:/i.test(tab.url || "")) {
        showPickerStatus("popupPickElementUnsupportedPage", "Open the picker on a normal http(s) web page.");
        return;
      }
      pickerTargetTabId = tab.id;
      sendPickerStart(tab.id);
    });
  } catch {
    showPickerStatus("popupPickElementStaleHint", "Could not reach this page. Reload it and try again.", { retry: true });
  }
}

if (pickElementBtn) {
  pickElementBtn.addEventListener("click", launchPickerForActiveTab);
}

if (pickElementRetry) {
  pickElementRetry.addEventListener("click", () => {
    const tabId = pickerTargetTabId;
    if (!tabId) return;
    hidePickerStatus();
    try {
      chrome.tabs.reload(tabId, () => {
        if (chrome.runtime?.lastError) {
          showPickerStatus("popupPickElementStaleHint", "Could not reload this page. Reload it manually and try again.", { retry: true });
          return;
        }
        // Give the reloaded document time to reach document_idle, then poll.
        setTimeout(() => sendPickerStart(tabId), 700);
      });
    } catch {
      showPickerStatus("popupPickElementStaleHint", "Could not reload this page. Reload it manually and try again.", { retry: true });
    }
  });
}

let urlRulesSaveTimer = null;
function flashUrlRulesSaved() {
  if (!urlRulesSaved) return;
  urlRulesSaved.hidden = false;
  clearTimeout(urlRulesSaveTimer);
  urlRulesSaveTimer = setTimeout(() => {
    urlRulesSaved.hidden = true;
  }, 1400);
}

urlRulesMode.addEventListener("change", async () => {
  await saveUrlRules({ mode: urlRulesMode.value });
  flashUrlRulesSaved();
});

urlRulesList.addEventListener("input", () => {
  renderRuleChips(urlRulesList.value);
  clearTimeout(urlRulesSaveTimer);
  urlRulesSaveTimer = setTimeout(async () => {
    await saveUrlRules({ rulesText: urlRulesList.value });
    flashUrlRulesSaved();
  }, 350);
});

if (urlRuleCurrentSiteBtn) {
  urlRuleCurrentSiteBtn.addEventListener("click", async () => {
    const host = urlRuleCurrentSiteBtn.dataset.host || "";
    if (!host) return;
    const next = appendRule(urlRulesList.value, host);
    urlRulesList.value = next;
    urlRulesMode.value = "blacklist";
    await saveUrlRules({ mode: "blacklist", rulesText: next });
    renderRuleChips(next);
    flashUrlRulesSaved();
  });
}

openPersonaBtn.addEventListener("click", () => {
  if (state?.hubUrl) {
    chrome.tabs.create({ url: state.hubUrl });
  }
});

signOutBtn.addEventListener("click", () => {
  forceLocalSignOut = false;
  signOutMessage.textContent = msg("popupSignOutConfirm");
  signOutYesBtn.textContent = msg("popupSignOutYes");
  connectedActions.hidden = true;
  signOutConfirm.hidden = false;
});

signOutCancelBtn.addEventListener("click", () => {
  forceLocalSignOut = false;
  signOutConfirm.hidden = true;
  connectedActions.hidden = false;
});

signOutYesBtn.addEventListener("click", async () => {
  const current = await readState();
  if (forceLocalSignOut) {
    await clearPairing({ unrevokedDeviceId: current.deviceId });
    renderSetup(await readState());
    return;
  }
  signOutYesBtn.disabled = true;
  const revoke = await revokeDeviceCredential(current.hubUrl, current.token, current.deviceId);
  signOutYesBtn.disabled = false;
  if (revoke.ok) {
    await clearPairing();
    renderSetup(await readState());
    return;
  }
  forceLocalSignOut = true;
  signOutMessage.textContent = msg("popupSignOutRevokeFailed", [revoke.error || "Network error"]);
  signOutYesBtn.textContent = msg("popupSignOutAnyway");
});

window.addEventListener("unload", () => {
  flowSeq++;
  stopPolling();
});

applyI18n();
readState().then(async (current) => {
  if (current.hubUrl && current.token) {
    renderConnected(current);
    return;
  }
  const pending = await readPendingPairing();
  if (pending) {
    state = current;
    hubUrlInput.value = pending.hubUrl;
    activeHubMeta = { hubUrl: pending.hubUrl, hubName: pending.hubName || pending.hubUrl };
    activeChallenge = {
      id: pending.id,
      secret: pending.secret,
      qr: pending.qr,
      expires_at: pending.expiresAt,
    };
    const seq = ++flowSeq;
    renderChallengeView(activeChallenge, { statusText: msg("popupWebAuthWaiting") });
    void pollOnce(seq);
    return;
  }
  renderSetup(current);
});
