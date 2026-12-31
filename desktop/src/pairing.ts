import { parseConnectInput } from "./connect-input.js";
import type { HubConnectInput } from "./connect-input.js";
import { groupForPairing, pairingEntries } from "./hub-group.js";
import type { HubGroup } from "./hub-group.js";

export function parsePairingLink(raw: string, options: { readonly allowLoopbackHTTP: boolean }): HubConnectInput | undefined {
  if (!/^(?:persona|jarvis):\/\/pair\/?\?/i.test(raw.trim())) return undefined;
  try {
    const input = parseConnectInput(raw, options);
    return input.kind === "hub" && input.autoSignIn ? input : undefined;
  } catch {
    return undefined;
  }
}

export function pairingIsKnown(group: HubGroup, input: HubConnectInput): boolean {
  return Boolean(groupForPairing([group], input)) && pairingEntries(input).every(entry => {
    const known = group.addresses.find(saved => saved.url === entry.url);
    return Boolean(known) && (!entry.pin || entry.pin === known?.pin) && (!entry.pinNext || entry.pinNext === known?.pinNext);
  });
}
