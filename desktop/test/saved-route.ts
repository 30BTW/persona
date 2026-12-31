import { MAX_ALT_CANDIDATES, MAX_VIA_CANDIDATES } from "../src/connect-input.js";
import type { SavedHubRoute } from "../src/hub-route.js";
import type { HubAddress } from "../src/urls.js";

export function buildSavedHubRoute(input: {
  readonly primary: HubAddress;
  readonly hubId?: string;
  readonly alt?: readonly HubAddress[];
  readonly via?: readonly HubAddress[];
  readonly answeredMember?: HubAddress;
}): SavedHubRoute | undefined {
  const seen = new Set<string>([input.primary.url.href]);
  const alt: string[] = [];
  for (const item of input.alt ?? []) {
    if (alt.length >= MAX_ALT_CANDIDATES) break;
    if (seen.has(item.url.href)) continue;
    seen.add(item.url.href);
    alt.push(item.url.href);
  }
  const via: string[] = [];
  for (const item of [...(input.via ?? []), ...(input.answeredMember ? [input.answeredMember] : [])]) {
    if (via.length >= MAX_VIA_CANDIDATES) break;
    if (seen.has(item.url.href)) continue;
    seen.add(item.url.href);
    via.push(item.url.href);
  }
  if (alt.length === 0 && via.length === 0) return undefined;
  const cleanHubId = input.hubId;
  return {
    primary: input.primary.url.href,
    ...(cleanHubId ? { hubId: cleanHubId } : {}),
    ...(alt.length > 0 ? { alt } : {}),
    ...(via.length > 0 ? { via } : {}),
  };
}
