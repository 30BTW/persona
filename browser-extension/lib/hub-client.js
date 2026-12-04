// Hub HTTP client for Browser QR Sign-in and main-conversation message delivery.
// Uses only revocable web device credentials issued by /api/v1/auth/browser-login/*.

export const EXTENSION_CLIENT_HEADER = "browser-extension/1";
export const REQUEST_TIMEOUT_MS = 15_000;

export class HubRequestError extends Error {
  constructor(message, { status = 0, code = "", state = "", needsAuth = false, preserveOpId = false } = {}) {
    super(message);
    this.name = "HubRequestError";
    this.status = status;
    this.code = code;
    this.state = state;
    this.needsAuth = needsAuth;
    this.preserveOpId = preserveOpId;
  }
}

/** Validates and normalizes a user-supplied Persona server URL (http:// or https://, no trailing slash). */
export function normalizeHubUrl(raw) {
  const input = String(raw ?? "").trim();
  if (!input) return "";
  let parsed;
  try {
    parsed = new URL(input);
  } catch {
    return "";
  }
  if (parsed.protocol !== "http:" && parsed.protocol !== "https:") return "";
  if (!parsed.host || parsed.username || parsed.password) return "";
  const pathname = parsed.pathname.replace(/\/+$/, "");
  return `${parsed.origin}${pathname}`;
}

async function fetchJson(url, { method = "GET", headers = {}, body, timeoutMs = REQUEST_TIMEOUT_MS, fetchFn = fetch } = {}) {
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), timeoutMs);
  try {
    const res = await fetchFn(url, {
      method,
      headers: {
        ...(body !== undefined ? { "Content-Type": "application/json" } : {}),
        ...headers,
      },
      body: body !== undefined ? JSON.stringify(body) : undefined,
      cache: "no-store",
      signal: controller.signal,
    });
    const text = await res.text();
    let data = {};
    if (text) {
      try {
        data = JSON.parse(text);
      } catch {
        data = {};
      }
    }
    if (!res.ok) {
      const msg = (typeof data.error === "string" && data.error) || (typeof data.message === "string" && data.message) || `HTTP ${res.status}`;
      const code = typeof data.code === "string" ? data.code : "";
      const state = typeof data.state === "string" ? data.state : "";
      const needsAuth = res.status === 401;
      const preserveOpId = res.status >= 500 || res.status === 408 || res.status === 429;
      throw new HubRequestError(msg, { status: res.status, code, state, needsAuth, preserveOpId });
    }
    return data;
  } catch (err) {
    if (err instanceof HubRequestError) throw err;
    const msg = err?.name === "AbortError" ? "Request timed out" : (err?.message || "Network error");
    throw new HubRequestError(msg, { status: 0, preserveOpId: true });
  } finally {
    clearTimeout(timer);
  }
}

export async function checkHubHealth(hubUrl, { fetchFn = fetch, timeoutMs = REQUEST_TIMEOUT_MS } = {}) {
  const base = normalizeHubUrl(hubUrl);
  if (!base) throw new HubRequestError("Invalid server address", { status: 400 });
  const data = await fetchJson(`${base}/api/v1/health`, { fetchFn, timeoutMs });
  if (data.ok !== true) {
    throw new HubRequestError("Server did not report healthy", { status: 503 });
  }
  // The hub's public /health (sourcePublic: direct internet, forwarded proxy or
  // an untrusted container gateway) deliberately omits `features`; only trusted
  // sources receive it (server/internal/hub/hello.go healthWithSource). Treat an
  // absent list as "unknown", not "unsupported": proceed to start, and a genuinely
  // old hub answers 404. Only an explicit features array lacking the flag means no.
  const hasFeatureList = Array.isArray(data.features);
  const features = hasFeatureList ? data.features : [];
  const browserQrLogin = !hasFeatureList
    ? "unknown"
    : features.includes("browser_qr_login") ? "yes" : "no";
  return {
    hubUrl: base,
    hubName: typeof data.hub_name === "string" && data.hub_name.trim() ? data.hub_name.trim() : new URL(base).host,
    hubId: typeof data.hub_id === "string" ? data.hub_id : "",
    features,
    hasFeatureList,
    browserQrLogin,
    // Compatibility boolean: unknown stays optimistic (true); only an explicit "no" is false.
    supportsBrowserQrLogin: browserQrLogin !== "no",
  };
}

export async function startBrowserLogin(hubUrl, { name = "Persona Browser Extension", replaces = "" } = {}, { fetchFn = fetch, timeoutMs = REQUEST_TIMEOUT_MS } = {}) {
  const base = normalizeHubUrl(hubUrl);
  const payload = { name: String(name).trim().slice(0, 80) || "Persona Browser Extension" };
  if (replaces) payload.replaces = replaces;
  return fetchJson(`${base}/api/v1/auth/browser-login/start`, {
    method: "POST",
    body: payload,
    fetchFn,
    timeoutMs,
  });
}

/** Builds the Persona Web authorization URL carrying only the public request id (never the extension secret). */
export function buildAuthorizeBrowserUrl(hubUrl, requestId) {
  const base = normalizeHubUrl(hubUrl);
  const id = String(requestId ?? "").trim();
  if (!base || !id) return "";
  return `${base}/#/authorize-browser?request=${encodeURIComponent(id)}`;
}

export async function pollBrowserLogin(hubUrl, { id, secret }, { fetchFn = fetch, timeoutMs = REQUEST_TIMEOUT_MS } = {}) {
  const base = normalizeHubUrl(hubUrl);
  return fetchJson(`${base}/api/v1/auth/browser-login/poll`, {
    method: "POST",
    body: { id, secret },
    fetchFn,
    timeoutMs,
  });
}

export async function confirmBrowserLogin(hubUrl, { id, secret, number }, { fetchFn = fetch, timeoutMs = REQUEST_TIMEOUT_MS } = {}) {
  const base = normalizeHubUrl(hubUrl);
  return fetchJson(`${base}/api/v1/auth/browser-login/confirm`, {
    method: "POST",
    body: { id, secret, number },
    fetchFn,
    timeoutMs,
  });
}

/**
 * Revokes the extension's own device credential on the hub.
 * 401 and 404 mean the credential is already invalid/revoked and count as revoked.
 */
export async function revokeDeviceCredential(hubUrl, token, deviceId, { fetchFn = fetch, timeoutMs = REQUEST_TIMEOUT_MS } = {}) {
  const base = normalizeHubUrl(hubUrl);
  if (!base || !token || !deviceId) return { ok: true };
  try {
    await fetchJson(`${base}/api/v1/auth/tokens/${encodeURIComponent(deviceId)}`, {
      method: "DELETE",
      headers: {
        Authorization: `Bearer ${token}`,
        "X-Persona-Client": EXTENSION_CLIENT_HEADER,
      },
      fetchFn,
      timeoutMs,
    });
    return { ok: true };
  } catch (err) {
    if (err instanceof HubRequestError && (err.status === 401 || err.status === 404)) {
      return { ok: true };
    }
    return { ok: false, error: err?.message || "Revoke failed" };
  }
}

export function createClientMsgId(randomUuidFn = () => globalThis.crypto.randomUUID()) {
  // The hub's X-Persona-Op-Id receipt key must be a bare UUID
  // (server/internal/hub/clientops.go clientOpUUID), and its message middleware
  // rewrites client_msg_id to that same UUID. A "bext-" prefix belongs only to
  // UI-side attempt ids; the wire id is the UUID itself.
  return randomUuidFn();
}

const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

/**
 * Resolves the bare UUID to send as X-Persona-Op-Id from a caller id.
 * Accepts a bare UUID or the "bext-<uuid>" attempt id so an in-flight retry keeps
 * the same receipt key; mints a UUID only for non-UUID legacy/test ids.
 */
export function resolveOpId(clientMsgId, randomUuidFn = () => globalThis.crypto.randomUUID()) {
  const raw = String(clientMsgId ?? "").trim();
  if (UUID_RE.test(raw)) return raw;
  const prefixed = /([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$/i.exec(raw);
  if (prefixed && UUID_RE.test(prefixed[1])) return prefixed[1];
  return randomUuidFn();
}

/**
 * Resolves the user's Persona main conversation and sends the formatted message to it.
 * Falls back to POST /api/v1/assistant/conversations { main: true } when no main session exists yet.
 */
export async function sendToMainConversation({
  hubUrl,
  token,
  text,
  clientMsgId,
  images,
  fetchFn = fetch,
  timeoutMs = REQUEST_TIMEOUT_MS,
}) {
  const base = normalizeHubUrl(hubUrl);
  if (!base || !token) {
    throw new HubRequestError("Not signed in", { status: 401, needsAuth: true });
  }
  const authHeaders = {
    Authorization: `Bearer ${token}`,
    "X-Persona-Client": EXTENSION_CLIENT_HEADER,
  };
  const info = await fetchJson(`${base}/api/v1/assistant`, {
    method: "GET",
    headers: authHeaders,
    fetchFn,
    timeoutMs,
  });
  const machineId = (typeof info.main_machine_id === "string" && info.main_machine_id) ||
    (typeof info.machine_id === "string" && info.machine_id) || "";
  const mainSessionId = typeof info.main === "string" ? info.main : "";
  // Both the receipt header and client_msg_id carry the same bare UUID: the hub's
  // message client-op middleware rewrites client_msg_id to X-Persona-Op-Id anyway.
  const opId = resolveOpId(clientMsgId);
  const writeHeaders = {
    ...authHeaders,
    "X-Persona-Op-Id": opId,
  };
  // Hub message contract: images: [{ mime, data(base64) }] (server/internal/hub/http.go).
  const imagePayload = Array.isArray(images) && images.length
    ? { images: images.slice(0, 4).map((im) => ({ mime: im.mime || "image/png", data: im.data })) }
    : {};

  if (machineId && mainSessionId) {
    const res = await fetchJson(
      `${base}/api/v1/sessions/${encodeURIComponent(machineId)}/${encodeURIComponent(mainSessionId)}/messages`,
      {
        method: "POST",
        headers: writeHeaders,
        body: { text, client_msg_id: opId, ...imagePayload },
        fetchFn,
        timeoutMs,
      },
    );
    return { ok: true, machineId, sessionId: mainSessionId, clientMsgId: opId, response: res };
  }

  const created = await fetchJson(`${base}/api/v1/assistant/conversations`, {
    method: "POST",
    headers: writeHeaders,
    body: { prompt: text, main: true, ...imagePayload },
    fetchFn,
    timeoutMs,
  });
  return {
    ok: true,
    machineId: created?.session?.machine_id || machineId,
    sessionId: created?.session?.session_id || "",
    clientMsgId: opId,
    response: created,
  };
}
