// Several Feishu accounts on the hub's Lark gateway (docs/extensions/feishu.md "Multiple accounts", iOS LarkAccounts.swift). A request about
// another account than the hub's own (lark.account) names it with `ol_account`; the media URLs the hub hands out for
// such an account already carry it. The "Messages" page shows one account's chats at a time: the choice is kept per hub and sign-in scope.
import { t } from "../i18n";
import { useSyncExternalStore } from "react";
import { api, ApiError, credentialOwner, getToken, onCredentialChange } from "./api";
import { feedCacheScope, scopedKey } from "./feed-cache";

/** GET /api/v1/lark/accounts: one account signed in on the hub's Lark gateway. */
export interface LarkAccount {
  id: number;
  name?: string;
  avatar?: string;
  avatar_url?: string;
  tenant?: string;
  user_id?: string;
  signed_in: boolean;
  primary?: boolean;
  unread: number;
  quarantined?: boolean;
}

export interface LarkAccountList {
  accounts: LarkAccount[];
  /** lark.account: the one a request without `ol_account` is about. */
  default: number;
}

export { larkPath } from "./lark-path";

export const accountTitle = (a: Pick<LarkAccount, "id" | "name">) => a.name?.trim() || t("lib-lark-accounts.account_fallback", { id: a.id });

/** What an item's or a chat's `ol_account` is: a positive account number, else the hub's own (undefined). */
export function olAccount(v: unknown): number | undefined {
  return typeof v === "number" && Number.isInteger(v) && v > 0 ? v : undefined;
}

// ── the choice ───────────────────────────────────────────

const CHOICE_KEY = "lark.account";

function accountChoiceKey(): string | null {
  try {
    return scopedKey(feedCacheScope(), CHOICE_KEY);
  } catch {
    return null;
  }
}

function readCredentialOwner(): string {
  try {
    return typeof credentialOwner === "function" ? credentialOwner() : "";
  } catch {
    return "";
  }
}

function hasLiveCredentials(): boolean {
  try {
    const token = typeof getToken === "function" ? getToken().trim() : "";
    return Boolean(token) && !token.startsWith("jv_");
  } catch {
    return false;
  }
}

function readFeedScope(): string | null {
  try {
    return feedCacheScope();
  } catch {
    return null;
  }
}

function removeStoredKey(key: string | null): void {
  if (!key) return;
  try {
    localStorage.removeItem(key);
  } catch {
    // Storage disabled or blocked: cleanup is best-effort.
  }
}

const liveCredentialChecks = new Set<() => void>();

function subscribeLiveCredentials(onChange: () => void): () => void {
  // Anchor the current credential owner and scope before registering listeners so a normal cold start
  // does not fire a synthetic reset.
  let owner = readCredentialOwner();
  let scope = readFeedScope();
  let key = accountChoiceKey();

  const handleChange = () => {
    const prevKey = key;
    owner = readCredentialOwner();
    scope = readFeedScope();
    key = accountChoiceKey();
    removeStoredKey(CHOICE_KEY);
    removeStoredKey(prevKey);
    onChange();
  };

  const stopApi = typeof onCredentialChange === "function"
    ? onCredentialChange(() => {
        handleChange();
      })
    : () => {};

  const check = () => {
    const beforeOwner = owner;
    const nextOwner = readCredentialOwner();
    if (nextOwner !== beforeOwner) {
      if (owner === beforeOwner) handleChange();
      return;
    }
    const nextScope = readFeedScope();
    if (nextScope !== scope) {
      handleChange();
    }
  };

  liveCredentialChecks.add(check);
  const hasWindow = typeof window !== "undefined" && typeof window.addEventListener === "function";
  if (hasWindow) window.addEventListener("storage", check);

  return () => {
    liveCredentialChecks.delete(check);
    stopApi();
    if (hasWindow && typeof window.removeEventListener === "function") {
      window.removeEventListener("storage", check);
    }
  };
}

export interface LarkAccountsState {
  /** Signed-in accounts in the Lark gateway's order; empty from a hub that has no account list (one account). */
  accounts: LarkAccount[];
  default?: number;
  /** The account the "Messages" page shows: the chosen one while it is signed in, else the hub's own. */
  selected?: number;
  /** What the "Messages" page names as `ol_account`: undefined for the hub's own account. */
  request?: number;
  /** Whose chats they are, shown beside Lark while more than one account is signed in. */
  selectedName?: string;
}

export interface LarkAccountsDeps {
  list: () => Promise<LarkAccountList>;
  load: () => number | undefined;
  save: (id: number | undefined) => void;
  subscribeCredentials?: (onChange: () => void) => () => void;
  syncCredentials?: () => void;
  hasCredentials?: () => boolean;
}

export const liveAccountsDeps: LarkAccountsDeps = {
  list: () => api<LarkAccountList>("/lark/accounts"),
  load: () => {
    const key = accountChoiceKey();
    if (!key) return undefined;
    try {
      const raw = localStorage.getItem(key);
      return raw === null ? undefined : olAccount(Number(raw));
    } catch {
      return undefined;
    }
  },
  save: (id) => {
    const key = accountChoiceKey();
    if (!key) return;
    try {
      if (id === undefined) localStorage.removeItem(key);
      else localStorage.setItem(key, String(id));
    } catch {
      // a browser that keeps nothing: the choice lasts this tab
    }
  },
  subscribeCredentials: subscribeLiveCredentials,
  syncCredentials: () => {
    liveCredentialChecks.forEach((check) => check());
  },
  hasCredentials: hasLiveCredentials,
};

export class LarkAccountsStore {
  private list: LarkAccount[] = [];
  private def?: number;
  private chosen?: number;
  private s: LarkAccountsState = { accounts: [] };
  private listeners = new Set<() => void>();
  /** Reads of the list, numbered: the latest sent and the latest applied. */
  private asked = 0;
  private applied = 0;
  private credentialGeneration = 0;
  private lastRefreshGeneration = -1;
  private reloadScheduled = false;
  private disposed = false;
  private stopCredentials?: () => void;
  constructor(private deps: LarkAccountsDeps = liveAccountsDeps) {
    this.stopCredentials = deps.subscribeCredentials?.(() => {
      this.resetForCredential();
    });
    this.chosen = deps.load();
  }

  get state(): LarkAccountsState {
    return this.s;
  }
  subscribe = (l: () => void) => {
    this.listeners.add(l);
    return () => {
      this.listeners.delete(l);
    };
  };

  dispose() {
    this.disposed = true;
    this.stopCredentials?.();
    this.stopCredentials = undefined;
  }

  private resetForCredential() {
    this.credentialGeneration++;
    this.applied = ++this.asked;
    this.chosen = undefined;
    this.list = [];
    this.def = undefined;
    this.publish();
    this.scheduleReloadAfterReset();
  }

  private scheduleReloadAfterReset() {
    if (this.disposed || this.reloadScheduled || !this.listeners.size || !this.deps.hasCredentials?.()) return;
    this.reloadScheduled = true;
    queueMicrotask(() => {
      this.reloadScheduled = false;
      if (this.disposed || this.lastRefreshGeneration === this.credentialGeneration) return;
      if (!this.listeners.size || !this.deps.hasCredentials?.()) return;
      void this.refresh();
    });
  }

  private publish() {
    const selected = this.chosen !== undefined && this.list.some((a) => a.id === this.chosen) ? this.chosen : this.def;
    const request = selected !== undefined && selected !== this.def ? selected : undefined;
    const current = this.list.find((a) => a.id === selected);
    const next: LarkAccountsState = {
      accounts: this.list, default: this.def, selected, request,
      selectedName: this.list.length > 1 && current ? accountTitle(current) : undefined,
    };
    const same = next.selected === this.s.selected && next.request === this.s.request && next.default === this.s.default
      && next.selectedName === this.s.selectedName && JSON.stringify(next.accounts) === JSON.stringify(this.s.accounts);
    if (same) return;
    this.s = next;
    this.listeners.forEach((l) => l());
  }

  select(id: number) {
    if (id === this.s.selected) return;
    const gen = this.credentialGeneration;
    this.deps.syncCredentials?.();
    if (this.credentialGeneration !== gen) return;
    this.chosen = id;
    this.deps.save(id);
    this.publish();
  }

  /** Reads the list again (unread counts change with every message). A hub from before several accounts answers 404:
   * no chips, the hub's own account. Other failures keep the last list. */
  async refresh(): Promise<void> {
    this.deps.syncCredentials?.();
    // an answer to a read sent before the one already applied is older (bursts of pushes overlap): it keeps out
    const gen = this.credentialGeneration;
    this.lastRefreshGeneration = gen;
    const mine = ++this.asked;
    try {
      const r = await this.deps.list();
      this.deps.syncCredentials?.();
      if (mine < this.applied || this.credentialGeneration !== gen) return;
      this.applied = mine;
      this.list = (r.accounts ?? []).filter((a) => a.signed_in && !a.quarantined);
      this.def = r.default;
    } catch (e) {
      this.deps.syncCredentials?.();
      if (!(e instanceof ApiError && e.status === 404) || mine < this.applied || this.credentialGeneration !== gen) return;
      this.applied = mine;
      this.list = [];
      this.def = undefined;
    }
    this.publish();
  }
}

export const larkAccounts = new LarkAccountsStore();

export function useLarkAccounts(): LarkAccountsState {
  return useSyncExternalStore(larkAccounts.subscribe, () => larkAccounts.state);
}
