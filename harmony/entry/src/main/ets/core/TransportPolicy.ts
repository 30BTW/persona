export const AGENT_MESSAGE_HOLD = "agent_message_hold";
export const CLOSEOUT_MARKDOWN_FEATURE = "closeout.markdown.v1";
export const FEED_FULL_FEATURE = "feed_full";

export function isAgentMessagePost(method: string, path: string): boolean {
  return method === "POST" && /^\/api\/v1\/sessions\/[^/]+\/[^/]+\/messages$/.test(path);
}

export function isAssistantFeedGet(method: string, path: string): boolean {
  return method.toUpperCase() === "GET" && /^\/api\/v1\/assistant\/conversations\/[^/?]+\/feed(?:\?|$)/.test(path);
}

export function mergeFeatureHeader(existing: string | undefined, required: string): string {
  const out: string[] = [];
  const seen = new Set<string>();
  for (const rawList of [existing || "", required || ""]) {
    for (const token of rawList.split(",")) {
      const clean = token.trim();
      if (!clean || seen.has(clean)) continue;
      seen.add(clean);
      out.push(clean);
    }
  }
  return out.join(", ");
}

export function resolveHttpFeaturesHeader(method: string, path: string, existing: string | undefined): string | undefined {
  const verb = method.toUpperCase();
  if (isAgentMessagePost(verb, path)) {
    return mergeFeatureHeader(existing, AGENT_MESSAGE_HOLD);
  }
  if (verb === "GET") {
    let merged = mergeFeatureHeader(existing, CLOSEOUT_MARKDOWN_FEATURE);
    if (isAssistantFeedGet(verb, path)) {
      merged = mergeFeatureHeader(merged, FEED_FULL_FEATURE);
    }
    return merged || undefined;
  }
  const clean = mergeFeatureHeader(existing, "");
  return clean || undefined;
}

/** A 202 alone is not a delivery receipt. Only accept custody for this exact Agent operation. */
export function heldReceipt202(body: string, operation: string): string {
  try {
    const reply = JSON.parse(body) as Record<string, Object>;
    if (reply.state === "unknown" || reply.delivered === "unknown") return "unknown";
    const held = reply.undelivered as Record<string, Object> | undefined;
    if (operation && reply.delivered === "later" && held?.id === operation && typeof held.computer === "string" &&
      held.computer.length > 0 && (held.state === "waiting" || held.state === "failed")) return "held";
  } catch { /* The operation remains unsettled until the hub says otherwise. */ }
  return "pending";
}

export interface PlanOverlapRef {
  readonly todoId: string;
  readonly todoTitle: string;
  readonly todoUrl: string;
}

/** Extracts existing task link metadata from a 409 `plan_overlap` refusal on task-plan start. */
export function planOverlapRef(method: string, path: string, status: number, body: string): PlanOverlapRef | undefined {
  if (!body || body.length >= 65536 || method !== "POST" || status !== 409) return undefined;
  if (!/^\/api\/v1\/task-plans\/[^/?]+\/start(?:\?manager=[^&#]+)?$/.test(path)) return undefined;
  try {
    const response = JSON.parse(body) as Record<string, Object>;
    if (response["code"] !== "plan_overlap") return undefined;
    const todoId = typeof response["todo_id"] === "string" ? (response["todo_id"] as string).trim() : "";
    const todoTitle = typeof response["todo_title"] === "string" ? (response["todo_title"] as string).trim() : "";
    const todoUrl = typeof response["todo_url"] === "string" ? (response["todo_url"] as string).trim() : "";
    if (!todoId && !todoUrl) return undefined;
    return { todoId, todoTitle, todoUrl };
  } catch {
    return undefined;
  }
}

/** Only these authenticated mutations use the Hub's public error text in their row. */
export function publicMutationError(method: string, path: string, status: number, body: string): string {
  if (!body || body.length >= 65536) return "";
  const direction = method === "PUT" && status >= 400 && status < 500 &&
    /^\/api\/v1\/assistant\/sessions\/[^/]+\/[^/]+\/direction$/.test(path);
  const brief = method === "POST" && [400, 403, 409, 423, 502, 503].includes(status) &&
    /^\/api\/v1\/(?:todos\/[^/?]+\/accept|later\/[^/?]+\/handled)(?:\?manager=[^&#]+)?$/.test(path);
  const planOverlap = method === "POST" && status === 409 &&
    /^\/api\/v1\/task-plans\/[^/?]+\/start(?:\?manager=[^&#]+)?$/.test(path);
  if (!direction && !brief && !planOverlap) return "";
  try {
    const response = JSON.parse(body) as Record<string, Object>;
    if (planOverlap && response["code"] !== "plan_overlap") return "";
    const explanation = response["error"];
    return typeof explanation === "string" ? explanation.trim().slice(0, 512) : "";
  } catch {
    return "";
  }
}

/** Localized, plain-language explanation written by the Hub (`user_message`) for 5xx failures and computer-named refusals. */
export function hubUserMessage(status: number, body: string, requestId = ""): string {
  if (!body || body.length >= 65536 || status < 400) return "";
  try {
    const response = JSON.parse(body) as Record<string, Object>;
    const raw = response["user_message"];
    if (typeof raw !== "string") return "";
    const text = raw.trim().slice(0, 512);
    if (!text) return "";
    if (status >= 500 && status < 600) {
      const rid = requestId.trim().slice(0, 64);
      return rid ? `${text} (HTTP ${status}, ${rid})` : `${text} (HTTP ${status})`;
    }
    return text;
  } catch {
    return "";
  }
}

/** Only explicit refusal evidence permits replacing a dispatched write. */
export function writeResultUnknown(status: number, body = "", gitPull = false): boolean {
  if (body) {
    try {
      const data = JSON.parse(body) as Record<string, unknown>;
      if (data.state === "unknown" || data.state === "pending" || data.delivered === "unknown" || data.delivered === "yes") return true;
      if (data.delivered === "none") return false;
      // The node sends these codes before it runs git pull. Older proxies may return them with HTTP 502.
      if (gitPull && typeof data.code === "string" &&
          ["no_directory", "not_a_repository", "detached_head", "no_upstream", "uncommitted_changes"].includes(data.code)) return false;
    } catch { /* An unreadable response is not proof of no side effect. */ }
  }
  return ![400, 401, 403, 404, 405, 409, 410, 413, 415, 422].includes(status);
}
