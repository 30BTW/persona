import { formatSelectionMessage } from "./lib/context-xml.js";
import { createClientMsgId, HubRequestError, sendToMainConversation } from "./lib/hub-client.js";
// url-rules.js installs globalThis.PersonaUrlRules (no ESM exports) so the same
// file also runs as a classic content script; import it for its side effect.
import "./lib/url-rules.js";
import { saveUrlRules, readState, toggleShowSelectionButton, clearPairing } from "./lib/storage.js";

const { appendRule, hostRuleForUrl } = globalThis.PersonaUrlRules;

const CONTEXT_MENU_ID = "persona-comment-selection";
const DISABLE_SITE_MENU_ID = "persona-disable-site";

function msg(key, substitutions) {
  try {
    return chrome.i18n.getMessage(key, substitutions) || key;
  } catch {
    return key;
  }
}

function registerContextMenu() {
  chrome.contextMenus.removeAll(() => {
    chrome.contextMenus.create({
      id: CONTEXT_MENU_ID,
      title: msg("contextMenuSend"),
      contexts: ["selection"],
    });
    // One-click "disable on this site"; available both on page and selection contexts.
    chrome.contextMenus.create({
      id: DISABLE_SITE_MENU_ID,
      title: msg("contextMenuDisableSite"),
      contexts: ["page", "selection", "action"],
    });
  });
}

chrome.runtime.onInstalled.addListener(() => {
  registerContextMenu();
});

chrome.runtime.onStartup.addListener(() => {
  registerContextMenu();
});

async function disableOnSite(pageUrl) {
  const hostRule = hostRuleForUrl(pageUrl);
  if (!hostRule) return { ok: false, reason: "unsupported_url" };
  const state = await readState();
  // "Disable on this site" always lands in blacklist semantics: if the user was in
  // whitelist mode, switch to blacklist and preserve their existing text as rules.
  const nextText = appendRule(state.urlRules, hostRule);
  await saveUrlRules({ mode: "blacklist", rulesText: nextText });
  return { ok: true, rule: hostRule, mode: "blacklist", rulesText: nextText };
}

chrome.contextMenus.onClicked.addListener((info, tab) => {
  if (info.menuItemId === DISABLE_SITE_MENU_ID) {
    const pageUrl = info.pageUrl || tab?.url || "";
    void disableOnSite(pageUrl);
    return;
  }
  if (info.menuItemId !== CONTEXT_MENU_ID || !tab?.id) return;
  const selectionText = typeof info.selectionText === "string" ? info.selectionText : "";
  chrome.tabs.sendMessage(
    tab.id,
    {
      type: "persona.openPopover",
      selectionText,
      pageUrl: info.pageUrl || tab.url || "",
      pageTitle: tab.title || "",
    },
    () => {
      // Restricted pages (chrome://, Chrome Web Store) do not run content scripts; ignore lastError.
      void chrome.runtime.lastError;
    },
  );
});

// Global keyboard shortcuts (chrome.commands). The toggle flips the same stored
// flag the popup switch uses; storage.onChanged updates every open tab.
// chrome.commands and the content-script in-page fallback can both observe the
// same chord in shells that deliver commands late; collapse toggles within 600ms.
let lastToggleAt = 0;
async function runTogglePersona() {
  const now = Date.now();
  if (now - lastToggleAt < 600) return null;
  lastToggleAt = now;
  const enabled = await toggleShowSelectionButton();
  const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
  if (tab?.id) {
    chrome.tabs.sendMessage(tab.id, { type: "persona.enabledChanged", enabled }, () => void chrome.runtime.lastError);
  }
  return enabled;
}

if (chrome.commands?.onCommand) {
  chrome.commands.onCommand.addListener(async (command) => {
    try {
      if (command === "toggle-persona") {
        await runTogglePersona();
        return;
      }
      if (command === "annotate-page") {
        const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
        if (tab?.id) {
          chrome.tabs.sendMessage(tab.id, { type: "persona.startAnnotation" }, () => void chrome.runtime.lastError);
        }
      }
    } catch {
      // commands unavailable in restricted contexts; the popup toggle still works.
    }
  });
}

async function handleSendComment(payload) {
  const state = await readState();
  if (!state.hubUrl || !state.token) {
    return {
      ok: false,
      needsAuth: true,
      preserveOpId: false,
      error: msg("errorNotSignedIn"),
    };
  }

  // Annotation requests already carry a complete formatted block as payload.text
  // and may have no selection; only selection comments need formatSelectionMessage.
  let formatted = "";
  if (typeof payload.text !== "string" || !payload.text) {
    try {
      formatted = formatSelectionMessage({
        title: payload.title || "",
        url: payload.url || "",
        selection: payload.selection || "",
        comment: payload.comment || "",
        defaultComment: msg("popoverDefaultComment"),
      });
    } catch {
      return {
        ok: false,
        needsAuth: false,
        preserveOpId: false,
        error: msg("errorNoSelection"),
      };
    }
  }

  const clientMsgId = typeof payload.clientMsgId === "string" && payload.clientMsgId.trim()
    ? payload.clientMsgId.trim()
    : createClientMsgId();

  // Annotation messages already carry a formatted <persona-context kind="annotation">
  // block as payload.text; selection comments go through formatSelectionMessage above.
  const finalText = typeof payload.text === "string" && payload.text ? payload.text : formatted;
  const images = Array.isArray(payload.images)
    ? payload.images
        .filter((im) => im && typeof im.data === "string" && im.data)
        .slice(0, 4)
        .map((im) => ({ mime: im.mime || "image/png", data: im.data }))
    : undefined;

  try {
    const result = await sendToMainConversation({
      hubUrl: state.hubUrl,
      token: state.token,
      text: finalText,
      clientMsgId,
      images,
    });
    return {
      ok: true,
      clientMsgId: result.clientMsgId,
      sessionId: result.sessionId,
      machineId: result.machineId,
    };
  } catch (err) {
    if (err instanceof HubRequestError && err.needsAuth) {
      await clearPairing();
      return {
        ok: false,
        needsAuth: true,
        preserveOpId: false,
        error: msg("errorSessionExpired"),
      };
    }
    const reason = err?.message || "Unknown error";
    return {
      ok: false,
      needsAuth: false,
      preserveOpId: Boolean(err instanceof HubRequestError && err.preserveOpId),
      error: msg("errorSendFailed", [reason]),
    };
  }
}

chrome.runtime.onMessage.addListener((message, sender, sendResponse) => {
  if (!message || typeof message.type !== "string") return false;

  if (message.type === "persona.getSettings") {
    readState()
      .then((state) => {
        sendResponse({
          connected: Boolean(state.hubUrl && state.token),
          hubName: state.hubName,
          hubUrl: state.hubUrl,
          showSelectionButton: state.showSelectionButton,
          annotateEnabled: state.annotateEnabled,
          inPageHotkeys: state.inPageHotkeys,
          urlRulesMode: state.urlRulesMode,
          urlRules: state.urlRules,
        });
      })
      .catch(() => {
        sendResponse({
          connected: false,
          hubName: "",
          hubUrl: "",
          showSelectionButton: true,
          annotateEnabled: true,
          inPageHotkeys: true,
          urlRulesMode: "blacklist",
          urlRules: "",
        });
      });
    return true;
  }

  if (message.type === "persona.toggleEnabled") {
    runTogglePersona()
      .then((enabled) => sendResponse({ ok: true, enabled }))
      .catch((err) => sendResponse({ ok: false, error: err?.message || "toggle failed" }));
    return true;
  }

  if (message.type === "persona.getCommandBindings") {
    if (!chrome.commands?.getAll) {
      sendResponse({ ok: false, commands: [] });
      return false;
    }
    chrome.commands.getAll((commands) => {
      if (chrome.runtime.lastError) {
        sendResponse({ ok: false, commands: [], error: chrome.runtime.lastError.message });
      } else {
        sendResponse({ ok: true, commands: commands || [] });
      }
    });
    return true;
  }

  if (message.type === "persona.captureScreenshot") {
    // dataUrl of the visible viewport; the content script crops it to the annotated
    // region/element. Aim at the requesting content script's own window: when the
    // user has multiple Chrome windows, `undefined` would capture whichever window
    // currently has OS focus (and can even hit a chrome:// page -> permission error).
    const windowId = sender?.tab?.windowId;
    const capture = (winId) => {
      try {
        chrome.tabs.captureVisibleTab(winId, { format: "png" }, (dataUrl) => {
          if (chrome.runtime.lastError || !dataUrl) {
            sendResponse({ ok: false, error: chrome.runtime.lastError?.message || "capture failed" });
          } else {
            sendResponse({ ok: true, dataUrl });
          }
        });
      } catch (err) {
        sendResponse({ ok: false, error: err?.message || "capture threw" });
      }
    };
    capture(typeof windowId === "number" ? windowId : undefined);
    return true;
  }

  if (message.type === "persona.disableOnSite") {
    disableOnSite(message.url || "")
      .then((res) => sendResponse(res))
      .catch((err) => sendResponse({ ok: false, reason: "error", error: err?.message || "Unexpected error" }));
    return true;
  }

  if (message.type === "persona.sendComment") {
    handleSendComment(message)
      .then((res) => sendResponse(res))
      .catch((err) => {
        sendResponse({
          ok: false,
          needsAuth: false,
          preserveOpId: true,
          error: msg("errorSendFailed", [err?.message || "Unexpected error"]),
        });
      });
    return true;
  }

  return false;
});
