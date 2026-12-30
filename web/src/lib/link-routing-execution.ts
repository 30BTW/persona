// Hub-backed execution for links routed to another machine. This is the only remote open path; the optional Electron
// bridge is for opening a validated URL on the local desktop shell.
import { api, ApiError, enc } from "./api";
import { getState } from "./store";
import { toast } from "../ui/atoms";
import { t } from "../i18n";
import { linkRoutingBrowserID, linkRoutingProfileID, linkRoutingRequestID, type BrowserInfo, type BrowsersListReply, type OpenURLRequest } from "./link-routing-wire";

export interface RemoteOpenArgs {
  machineId: string;
  url: string;
  requestId?: string;
  browserId?: string;
  profileId?: string;
  allowPrivateNetwork?: boolean;
}

export function makeRequestId(): string {
  const bytes = new Uint8Array(12);
  if (typeof crypto !== "undefined" && crypto.getRandomValues) crypto.getRandomValues(bytes);
  else for (let i = 0; i < bytes.length; i += 1) bytes[i] = Math.floor(Math.random() * 256);
  return Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("");
}

export async function fetchMachineBrowsers(machineId: string): Promise<BrowserInfo[]> {
  const reply = await api<BrowsersListReply>(`/machines/${enc(machineId)}/browsers`);
  return reply.browsers ?? [];
}

function machineName(machineId: string): string {
  return getState().machines.find((machine) => machine.id === machineId)?.name || machineId;
}

function errorMessage(error: unknown, name: string): string {
  if (error instanceof ApiError) {
    switch (error.code) {
      case "forbidden":
        return t("link-routing.forbidden");
      case "rate_limited":
        return t("link-routing.rate_limited");
      case "link_url_invalid":
        return t("link-routing.invalid_url");
      case "link_metadata_blocked":
        return t("link-routing.metadata_blocked");
      case "link_private_network_blocked":
        return t("link-routing.private_blocked");
      case "browser_unknown":
        return t("link-routing.browser_unknown");
      case "browser_unavailable":
        return t("link-routing.browser_unavailable");
      case "browser_failed":
        return t("link-routing.browser_failed");
      case "node_outdated":
        return t("link-routing.node_outdated", { machine: name });
      default:
        break;
    }
  }
  return t("link-routing.open_failed", { machine: name });
}

/** Config-write failures run after the app has booted; keeping these strings out of the first-screen catalog. */
export function notifyRoutingConfigConflict(): void {
  toast(t("link-routing.conflict"), "error");
}

export function notifyRoutingConfigSaveFailed(): void {
  toast(t("link-routing.save_failed"), "error");
}

/** POST the validated URL to the target node and show an immediate receipt. */
export async function openRemoteLink(args: RemoteOpenArgs): Promise<boolean> {
  return (await openRemoteLinkDetailed(args)).ok;
}

export interface RemoteOpenResult {
  ok: boolean;
  /** Stable server error code when the call failed (e.g. link_private_network_blocked). */
  code?: string;
}

/** Same as openRemoteLink but returns the failure code so the picker can offer a one-shot retry. */
export async function openRemoteLinkDetailed(args: RemoteOpenArgs): Promise<RemoteOpenResult> {
  const name = machineName(args.machineId);
  const request: OpenURLRequest = {
    url: args.url,
    request_id: linkRoutingRequestID(args.requestId ?? makeRequestId()),
    ...(args.browserId ? { browser_id: linkRoutingBrowserID(args.browserId) } : {}),
    ...(args.profileId ? { profile_id: linkRoutingProfileID(args.profileId) } : {}),
    ...(args.allowPrivateNetwork ? { allow_private_network: true } : {}),
  };

  toast(t("link-routing.opening", { machine: name }), "info");
  try {
    const reply = await api<{ opened?: boolean }>(`/machines/${enc(args.machineId)}/open-url`, {
      method: "POST",
      json: request,
    });
    if (reply.opened === false) throw new Error("open-url was not accepted");
    return { ok: true };
  } catch (error) {
    // The picker overlay offers the explicit "allow private/link-local once" opt-in before calling, so no
    // action-bearing toast is rendered here (keeps this helper a pure API/feedback module).
    toast(errorMessage(error, name), "error");
    return { ok: false, code: error instanceof ApiError ? error.code : undefined };
  }
}
