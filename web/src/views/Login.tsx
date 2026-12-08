import { lazy, Suspense, useEffect, useState } from "react";
import { ApiError, errorText } from "../lib/api";
import { pair } from "../lib/auth";
import { checkSignInInput } from "../lib/login-link";
import { here, rememberHub } from "../lib/hubs";
import { Button, cx, Spinner } from "../ui/atoms";
import { AppMark } from "../ui/AppMark";
import { DisclosureSection } from "../ui/DisclosureSection";
import { Icon } from "../ui/icons";
import { OtherHubs } from "./Hubs";
import { t } from "../i18n";
import { tRich } from "../i18n/rich";
import type { PasswordState } from "../lib/password";

import { BrowserLoginQR } from "./BrowserLoginQR";

const PasswordLogin = lazy(() => import("./PasswordLogin").then((m) => ({ default: m.PasswordLogin })));

// what went wrong, under the button of the form it came from (the link's, or the master key's)
const formError = "text-center text-[12.5px] text-red";

// The platform paths the Help panel and the QR hint share, so the two never drift (UX review D1). Each path uses the
// menu names of that platform's current Settings (web and Android nest Devices under Advanced; Apple is
// Advanced › Devices & Pairing › Devices).
const PLATFORM_PATHS: readonly (readonly [string, string])[] = [
  ["login.platform_web", "login.path_web_devices"],
  ["login.platform_apple", "login.path_apple_devices"],
  ["login.platform_android", "login.path_android_devices"],
];

// Sign in without a terminal (docs/assistant/onboarding.md 4.2, 4.5): first a login link from a device that is already
// signed in (Settings › Advanced › Devices › Connect a new device › Browser makes a `#token=jp_…` link: opened here it
// signs in by itself, App.tsx), then a pasted link. The hub's own master key is a folded advanced method and the page
// never prints its file path or shell commands (UX review G1); the CLI recipes stay in the operations docs. `error` is
// what went wrong with a token that came in the link. Each form says what went wrong under its own button, and editing
// its field takes that away (web usability audit item 41).
export function Login({ onDone, error: linkError = "" }: { onDone: () => void; error?: string }) {
  const [passwordMode, setPasswordMode] = useState(false);
  // The hub's self-reported name for the identity line (D3); the host is the synchronous fallback.
  const [hubName, setHubName] = useState("");
  const host = typeof window === "undefined" ? "" : window.location.host;
  useEffect(() => {
    let live = true;
    import("../lib/password")
      .then((m) => m.passwordApi<PasswordState>("/state"))
      .then((s) => {
        if (!live) return;
        setPasswordMode(s.enabled);
        const name = s.hub_name?.trim().slice(0, 64) ?? "";
        if (name) {
          setHubName(name);
          void rememberHub(here(), name);
        }
      })
      .catch(() => {});
    return () => {
      live = false;
    };
  }, []);
  useEffect(() => void rememberHub(here()), []);

  const [link, setLink] = useState("");
  const [master, setMaster] = useState("");
  const [busy, setBusy] = useState<"" | "link" | "master">("");
  // the link form's error (a shape problem or a link's token that didn't work starts there) and the master key's
  const [error, setError] = useState(linkError);
  const [masterError, setMasterError] = useState("");
  const [panel, setPanel] = useState<"qr" | "help" | "advanced" | null>(null);

  const submitLink = async (e: React.FormEvent) => {
    e.preventDefault();
    if (busy) return;
    // Shape check first (G3): a typo or a foreign page gets its own message instead of a hub rejection.
    const check = checkSignInInput(link);
    if (check.kind !== "ready") {
      setError(t(check.kind === "malformed" ? "login.err_link_format" : "login.err_link_not_persona"));
      return;
    }
    setBusy("link");
    setError("");
    try {
      await pair(check.value);
      onDone();
    } catch (err) {
      const msg = errorText(err);
      const invalid = (err instanceof ApiError && err.status === 401) || msg === "invalid token";
      setError(invalid ? t("login.invalid_link") : msg);
    } finally {
      setBusy("");
    }
  };

  const submitMaster = async (e: React.FormEvent) => {
    e.preventDefault();
    const tok = master.trim();
    if (!tok || busy) return;
    setBusy("master");
    setMasterError("");
    try {
      await pair(tok);
      onDone();
    } catch (err) {
      const msg = errorText(err);
      const invalid = (err instanceof ApiError && err.status === 401) || msg === "invalid token";
      setMasterError(invalid ? t("login.invalid_token") : msg);
    } finally {
      setBusy("");
    }
  };

  const field = "flex min-h-11 items-center gap-2 rounded-control bg-inset px-3 shadow-hairline focus-within:shadow-[0_0_0_1px_var(--line-strong)]";
  // Sans for the pasted link/key: the value and the placeholder use one typeface (UX review G3 noted the mono/sans mix).
  const input = "min-w-0 flex-1 bg-transparent text-meta text-ink outline-none placeholder:text-ink-3";

  if (passwordMode) {
    return (
      <div>
        <Suspense fallback={<Spinner />}>
          <PasswordLogin onDone={onDone} error={linkError} />
        </Suspense>
        <button type="button" onClick={() => setPasswordMode(false)} className="mx-auto mb-6 block text-ink-2">
          {t("login.password_pairing")}
        </button>
      </div>
    );
  }

  const identity = hubName || host;

  return (
    // Top-anchored rather than vertically centered: opening a panel changes the column's height, and centering the
    // whole column moved the logo by ~200px (UX review D2). The brand header and the link field stay at one y.
    <div className="flex min-h-full justify-center bg-page px-5 py-10 sm:py-14">
      <div className="w-full max-w-[400px]" style={{ animation: "fade-up 450ms cubic-bezier(0.23,1,0.32,1) both" }}>
        <header className="mb-6 flex flex-col items-center gap-3 text-center">
          <AppMark size={80} radius={20} className="shadow-raised" />
          <h1 id="login-title" className="text-2xl font-semibold tracking-tight text-ink">
            {t("login.title")}
          </h1>
          {/* D3: which hub/site this page signs in to; the name comes from the hub, the host is always known. */}
          <p className="flex h-5 max-w-full items-center justify-center gap-1.5 whitespace-nowrap text-meta">
            <Icon name="hub" size={14} className="shrink-0 text-ink-3" />
            {tRich("login.signing_into", {
              hub: <span className="min-w-0 truncate font-semibold text-ink">{identity}</span>,
            })}
            {hubName && host && hubName !== host && (
              <span className="min-w-0 truncate font-mono text-submeta text-ink-3">{host}</span>
            )}
          </p>
        </header>

        <div className="rounded-card bg-surface shadow-card">
          <form onSubmit={submitLink} aria-labelledby="login-title" className="p-2">
            <div className="flex items-center gap-2">
              <label className={cx(field, "min-w-0 flex-1")}>
                <Icon name="link" size={14} className="text-ink-3" />
                <input
                  autoFocus={typeof document === "undefined" || !document.documentElement.classList.contains("is-spatial")}
                  type="text"
                  value={link}
                  onChange={(e) => {
                    setLink(e.target.value);
                    setError("");
                  }}
                  placeholder={t("login.link_placeholder")}
                  aria-label={t("login.link_placeholder")}
                  aria-describedby="login-link-error"
                  aria-invalid={error ? true : undefined}
                  autoComplete="off"
                  autoCapitalize="off"
                  spellCheck={false}
                  className={input}
                />
              </label>
              <Button
                type="submit"
                tone="primary"
                disabled={!link.trim() || busy !== ""}
                aria-label={t("login.sign_in")}
                title={t("login.sign_in")}
                className="min-h-11 w-11 shrink-0 !p-0"
              >
                {busy === "link" ? <Spinner /> : <Icon name="arrowRight" size={20} />}
              </Button>
            </div>
            <p id="login-link-error" className={`mt-2 empty:hidden ${formError}`} role="alert">
              {error}
            </p>
          </form>
        </div>

        <div className="mt-5 flex justify-center gap-3">
          {([
            ["qr", "phone", "login.qr_short", "login.qr_open"],
            ["help", "info", "login.help_short", "login.get_link"],
            ["advanced", "key", "login.key_short", "login.advanced"],
          ] as const).map(([id, icon, caption, titleKey]) => (
            <button
              key={id}
              type="button"
              title={t(titleKey)}
              aria-label={t(titleKey)}
              aria-expanded={panel === id}
              aria-controls={`login-${id}`}
              onClick={() => setPanel(panel === id ? null : id)}
              className="group flex min-w-16 flex-col items-center gap-1.5 rounded-control text-meta text-ink-2"
            >
              <span
                className={cx(
                  "grid size-11 place-items-center rounded-full bg-surface shadow-hairline group-hover:bg-hover",
                  panel === id && "bg-field ring-1 ring-current",
                )}
              >
                <Icon name={icon} size={20} />
              </span>
              {t(caption)}
            </button>
          ))}
        </div>

        <div id="login-qr" className="mt-4" hidden={panel !== "qr"}>
          {panel === "qr" && <BrowserLoginQR onDone={onDone} />}
        </div>

        <div id="login-help" hidden={panel !== "help"} className="mt-4 rounded-card bg-surface p-4 text-meta text-ink-2 shadow-card">
          <h2 className="mb-2 font-semibold text-ink">{t("login.get_link")}</h2>
          <p className="leading-relaxed">{t("login.help_intro")}</p>
          <ol className="mt-2 list-decimal space-y-2 pl-5 leading-relaxed">
            <li>
              {t("login.help_step1")}
              <div className="mt-1.5 space-y-1.5">
                {PLATFORM_PATHS.map(([labelKey, pathKey]) => (
                  <div key={pathKey} className="flex flex-col gap-0.5">
                    <span className="font-medium text-ink">{t(labelKey)}</span>
                    <span className="text-label leading-relaxed text-ink-2">{t(pathKey)}</span>
                  </div>
                ))}
              </div>
            </li>
            <li>{t("login.help_step2")}</li>
          </ol>
          <p className="mt-2 leading-relaxed">{t("login.help_scan")}</p>
          <p className="mb-3 mt-3">{t("login.credential_note")}</p>
          <DisclosureSection
            headerClassName="flex w-full min-w-0 items-center gap-2 py-2"
            bodyClassName="space-y-1.5 px-3 pb-2 text-label leading-relaxed text-ink-2"
            header={t("login.no_hub")}
          >
            <p>{t("login.no_hub_what")}</p>
            <p>{t("login.no_hub_yours")}</p>
            <p>{t("login.no_hub_others")}</p>
          </DisclosureSection>
        </div>

        <div id="login-advanced" hidden={panel !== "advanced"} className="mt-4 rounded-card bg-surface p-4 shadow-card">
          <form onSubmit={submitMaster} aria-label={t("login.connect")}>
            <p className="flex items-start gap-1.5 text-label leading-relaxed text-ink-2">
              <Icon name="warning" size={13} className="mt-0.5 shrink-0 text-orange" />
              <span>{t("login.master_warning")}</span>
            </p>
            <p className="mt-2 text-label leading-relaxed text-ink-2">{t("login.master_how")}</p>
            <button
              type="button"
              onClick={() => setPanel("help")}
              className="mt-1 inline-flex items-center gap-1 py-1 text-meta font-medium text-accent hover:underline"
            >
              <Icon name="info" size={14} />
              {t("login.get_link")}
            </button>
            <div className="mt-2 rounded-card bg-surface p-1.5 shadow-card">
              <label className={field}>
                <Icon name="key" size={14} className="text-ink-3" />
                <input
                  type="password"
                  value={master}
                  onChange={(e) => {
                    setMaster(e.target.value);
                    setMasterError("");
                  }}
                  placeholder={t("login.master_placeholder")}
                  aria-label={t("login.master_placeholder")}
                  autoComplete="off"
                  className={input}
                />
              </label>
              <Button type="submit" tone="secondary" disabled={!master.trim() || busy !== ""} className="mt-1.5 min-h-11 w-full">
                {busy === "master" ? <Spinner /> : t("login.connect")}
              </Button>
            </div>
            <p className={`mt-2 ${formError}`} role="alert">
              {masterError}
            </p>
          </form>
        </div>

        <OtherHubs />
      </div>
    </div>
  );
}
