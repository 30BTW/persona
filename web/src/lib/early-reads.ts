import { currentLanguage, preferredLanguage } from "../i18n";
import { api, credentialOwner, getToken } from "./api";
import { isMainConversationAddress } from "./first-screen-gate";
import { chosenManager, MANAGER_HEADER, managerHeaderFor } from "./manager-choice";
import type { AssistantInfo } from "./types";

type AssistantContext = { owner: string; token: string; page: string; route: string };
type AssistantAnswer = { body: AssistantInfo; etag: string | null | undefined };
let assistant: (AssistantContext & {
  lang: ReturnType<typeof preferredLanguage>;
  at: number;
  answer: Promise<AssistantAnswer>;
}) | undefined;

export function startEarlyReads(): void {
  if (!isMainConversationAddress()) return;
  const token = getToken();
  const { search, hash } = window.location;
  if (!token || new URLSearchParams(search).has("token") || new URLSearchParams(hash.slice(1)).has("token")) return;
  try {
    if (localStorage.getItem("persona.devMode") !== null) return;
  } catch {
    // Storage may be blocked.
  }
  const owner = credentialOwner();
  const page = chosenManager() ?? "";
  const route = managerHeaderFor("/assistant") ?? "";
  const lang = preferredLanguage();
  const at = Date.now();
  let etag: string | null | undefined;
  const answer = api<AssistantInfo>("/assistant", {
    cache: "no-store",
    token,
    tokenOwner: owner,
    skipManagerSelection: true,
    headers: { "Accept-Language": lang, ...(route && { [MANAGER_HEADER]: route }) },
    // Leave sign-in handling and GET deduplication to the store's ordinary read.
    isAuthContextCurrent: () => false,
    onResponse: (headers, code) => {
      if (code === 200) etag = headers.get("ETag");
    },
  }).then((body) => ({ body, etag }));
  void answer.catch(() => {});
  assistant = { owner, token, page, route, lang, at, answer };
}

export function takeEarlyAssistant({ owner, token, page, route }: AssistantContext): Promise<AssistantAnswer> | undefined {
  const early = assistant;
  assistant = undefined;
  if (!early || early.owner !== owner || early.token !== token || early.page !== page || early.route !== route
    || early.lang !== currentLanguage() || Date.now() - early.at > 15_000) return undefined;
  return early.answer;
}
