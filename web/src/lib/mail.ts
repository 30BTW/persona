// Inbox and Settings reach the live mailbox only through its enabled provider.
import { useEffect, useState, useSyncExternalStore } from "react";
import { credentialOwner, onCredentialChange, subscribeCredentialOwner } from "./api";
import { enabledModules, loadedModule, loadModule, subscribeModules, useModuleStates, type ModuleMailboxSettingsProps } from "../core/module-host";
import type { MailAccount } from "./agent-settings";
import { itemHeaders, useItemManager } from "./manager-choice";

/** Backward-compatible optional props accepted by MailSettings for integrations_v2 without altering ModuleMailboxSettingsProps. */
export interface MailSettingsProps extends ModuleMailboxSettingsProps {
  /** Suppress inline ExternalSourceSettingsEntry when the host renders PolicySummaryRow & ConnectedWorkGroup in its own slots. */
  hideExternalSources?: boolean;
  /** Suppress the "+ Add email" header button when the host places it in the L1 Hero control slot. */
  hideAddInHeader?: boolean;
  /** Override the Group heading (pass `""` to omit the duplicate "Mail" title in integrations_v2). */
  groupTitle?: string;
  /** Controlled open state for the Add Mail dialog (used by integrations_v2 L1 Hero CTA). */
  addOpen?: boolean;
  onAddOpenChange?: (open: boolean) => void;
  /** Reports loaded accounts and read error to the host so Hero status & L2/L3 slots stay in sync without a second request. */
  onAccountsChange?: (state: { accounts: MailAccount[] | null; error: string }) => void;
}

export type MailReading = { kind: "full" } | { kind: "stored"; reason: "mail-off" };
const FULL: MailReading = { kind: "full" };
const STORED: MailReading = { kind: "stored", reason: "mail-off" };

const provider = (s?: Parameters<typeof enabledModules>[0]) => enabledModules(s).find((m) => m.mailbox);
export function mailReading(s?: Parameters<typeof enabledModules>[0]): MailReading {
  return provider(s) ? FULL : STORED;
}

export function useMailReading(): MailReading {
  return useSyncExternalStore(subscribeModules, mailReading, mailReading);
}

export function useMailboxEnabled(): boolean {
  return useMailReading().kind === "full";
}

/** A failed module load leaves its archived body available. Remounting retries the import. */
export function useMailbox() {
  useModuleStates();
  const id = provider()?.id;
  const mailbox = id ? loadedModule(id)?.mailbox : undefined;
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    setFailed(false);
    if (!id || mailbox) return;
    let live = true;
    loadModule(id).catch(() => { if (live) setFailed(true); });
    return () => { live = false; };
  }, [id, mailbox]);
  return { mailbox, loading: !!id && !mailbox && !failed };
}

/** Whether `item`'s replies would be mail the hub can no longer send (`reading` is `stored`). */
export function mailItemReadOnly(reading: MailReading, item?: { source: string; mail?: unknown }): boolean {
  return reading.kind === "stored" && Boolean(item && (item.mail || item.source === "mail"));
}

// by credential owner and manager ("": the default's): each owner+manager keeps its own mail accounts
const EMPTY_ACCOUNTS: MailAccount[] = [];
const known = new Map<string, MailAccount[]>();
const inFlight = new Map<string, Promise<MailAccount[]>>();
const subscribeOwner = (listener: () => void) =>
  typeof window === "undefined"
    ? onCredentialChange(listener)
    : subscribeCredentialOwner(listener);
const accountsKey = (manager?: string, owner = credentialOwner()) =>
  `${owner}\u0000${itemHeaders(manager) ? manager! : ""}`;

subscribeOwner(() => {
  known.clear();
  inFlight.clear();
});

/** The mail accounts of manager (none: the default's), read again on every call (calls while one is out share it);
 *  the last answer is kept. */
export function loadMailAccounts(manager?: string): Promise<MailAccount[]> {
  const module = provider();
  if (!module) return Promise.resolve([]);
  const owner = credentialOwner();
  const key = accountsKey(manager, owner);
  let p = inFlight.get(key);
  if (!p) {
    const mailbox = loadedModule(module.id)?.mailbox;
    const request = mailbox
      ? mailbox.accounts(manager)
      : loadModule(module.id).then((code) =>
          provider() === module && credentialOwner() === owner ? code.mailbox!.accounts(manager) : [],
        );
    const flight = request
      .then((list) => {
        if (provider() !== module || credentialOwner() !== owner) return [];
        known.set(key, list);
        return list;
      })
      .finally(() => {
        if (inFlight.get(key) === flight) inFlight.delete(key);
      });
    p = flight;
    inFlight.set(key, flight);
  }
  return p;
}

/** The accounts of the manager whose item is shown (ItemManager; none: the default's), or of `owner.manager` when given
 *  (a new mail on the Inbox page: the current assistant's), the last known ones at once and the hub's answer when it
 *  comes. */
export function useMailAccounts(owner?: { manager: string | undefined }): MailAccount[] {
  const enabled = useMailboxEnabled();
  const shown = useItemManager();
  const credential = useSyncExternalStore(subscribeOwner, credentialOwner, credentialOwner);
  const manager = owner ? owner.manager : shown;
  const key = accountsKey(manager, credential);
  const [state, setState] = useState(() => ({ key, list: known.get(key) ?? EMPTY_ACCOUNTS }));
  useEffect(() => {
    if (!enabled) return;
    let live = true;
    loadMailAccounts(manager)
      .then((list) => {
        if (live && credentialOwner() === credential) setState({ key, list });
      })
      .catch(() => {});
    return () => {
      live = false;
    };
  }, [manager, key, enabled, credential]);
  if (!enabled) return EMPTY_ACCOUNTS;
  // A same-id account under another manager or credential is not evidence of this item's receiving address.
  return state.key === key ? state.list : known.get(key) ?? EMPTY_ACCOUNTS;
}

/** Tests only. */
export function resetMailForTests() {
  known.clear();
  inFlight.clear();
}
