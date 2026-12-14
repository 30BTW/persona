// Settings › Connections › Lark bot › credentials: where the app's access tokens come from (docs/extensions/bots.md "Token source").
// The App Secret (the default), or an installed extension that supplies the tokens (docs/extensions/lark-token-providers.md).
// Switching to an extension is one hub call, "Test and switch": the hub gets one token through the provider and asks for the bot's
// info, and only when both work does it save the choice and delete the stored App Secret. Switching back is saving an App Secret
// through the usual "Verify and save". The status shows the mode, the provider and the last result with its time, never a token.
import { useEffect, useState } from "react";
import { t } from "../../../i18n";
import { errorText } from "../../../lib/api";
import {
  switchTokenSource, testTokenSource, tokenSourceSwitch,
  type BotCredentials, type FeishuBotStatus, type TokenSource, type TokenSourceView,
} from "../../../lib/feishu-bot";
import { ago } from "../../../lib/format";
import type { ScopedAssistantClient } from "../../../lib/scoped-assistant-api";
import { Button, cx } from "../../../ui/atoms";
import { Row, settingsInputClass, SettingsHint } from "../SettingsParts";

/** The App Secret / extension choice; the extension option is off while no provider is installed. */
export function TokenSourceChoiceRow({ choice, onChoice, view, disabled }: {
  choice: TokenSource;
  onChoice: (next: TokenSource) => void;
  view: TokenSourceView;
  disabled?: boolean;
}) {
  const none = view.providers.length === 0;
  return (
    <>
      <Row label={t("settings-feishubot.token_source")}>
        <select
          value={choice}
          disabled={disabled}
          onChange={(e) => onChoice(e.target.value === "extension" ? "extension" : "secret")}
          aria-label={t("settings-feishubot.token_source")}
          className={cx(settingsInputClass, "max-w-60")}
        >
          <option value="secret">{t("settings-feishubot.token_source_secret")}</option>
          <option value="extension" disabled={none && choice !== "extension"}>{t("settings-feishubot.token_source_extension")}</option>
        </select>
      </Row>
      {none && view.source !== "extension" && <SettingsHint>{t("settings-feishubot.token_source_no_provider")}</SettingsHint>}
    </>
  );
}

/** The extension mode's rows: the provider picker, "Test and switch" (or "Test again"), the status and its hints. */
export function TokenProviderRows({ view, form, client, disabled, run, reloadAll, savedAppID, paired, larkcli }: {
  view: TokenSourceView;
  form: BotCredentials;
  client: ScopedAssistantClient;
  disabled?: boolean;
  /** The App ID the hub has now, and whether the bot is paired: switching to another app ends the pairing. */
  savedAppID: string;
  paired: boolean;
  /** lark-cli reads as the owner here: switching removes the profile Persona made for it, which held the App Secret. */
  larkcli: boolean;
  run: (what: string, call: () => Promise<FeishuBotStatus>, done?: string, replace?: boolean) => Promise<boolean>;
  reloadAll: () => Promise<void>;
}) {
  const [picked, setPicked] = useState(view.provider || view.providers[0]?.id || "");
  const [testing, setTesting] = useState(false);
  const [failure, setFailure] = useState("");
  useEffect(() => {
    // Follow the hub's provider when it changes, and drop a pick that is no longer installed.
    setPicked((cur) => view.provider || (view.providers.some((p) => p.id === cur) ? cur : view.providers[0]?.id || ""));
  }, [view.provider, view.providers]);

  const options = view.provider && !view.providers.some((p) => p.id === view.provider)
    ? [{ id: view.provider, name: view.providerName || view.provider, extension: "" }, ...view.providers]
    : view.providers;
  const active = view.source === "extension";
  const again = active && picked === view.provider;
  const name = options.find((p) => p.id === picked)?.name ?? picked;

  const test = async () => {
    setTesting(true);
    setFailure("");
    let words = "";
    const ok = await run(
      t("settings-feishubot.token_test_failed"),
      async () => {
        try {
          // "Test again" only tests (the saved app and provider); switching sends the form's app.
          return await (again ? testTokenSource(client) : switchTokenSource(tokenSourceSwitch(picked, form), client));
        } catch (e) {
          words = errorText(e);
          throw e;
        }
      },
      again ? t("settings-feishubot.token_test_ok") : t("settings-feishubot.token_switched", { provider: name }),
      true,
    );
    if (!ok) {
      setFailure(words || t("settings-feishubot.token_test_failed"));
      void reloadAll().catch(() => {}); // the hub records the failed test in its status
    }
    setTesting(false);
  };

  const otherApp = !again && paired && Boolean(savedAppID) && form.appID.trim() !== "" && form.appID.trim() !== savedAppID;
  const st = view.status;
  const when = st ? ago(new Date(st.at * 1000).toISOString()) : "";
  return (
    <>
      <Row label={t("settings-feishubot.token_provider")}>
        <select
          value={picked}
          disabled={disabled || testing || options.length === 0}
          onChange={(e) => { setPicked(e.target.value); setFailure(""); }}
          aria-label={t("settings-feishubot.token_provider")}
          className={cx(settingsInputClass, "max-w-60")}
        >
          {options.map((p) => <option key={p.id} value={p.id}>{p.name}</option>)}
        </select>
      </Row>
      {active && (
        <Row
          label={t("settings-feishubot.token_status")}
          hint={st && !st.ok && st.error ? st.error : undefined}
          wrapHint
        >
          <span className={cx("text-label", st ? (st.ok ? "text-green" : "text-red") : "text-ink-3")}>
            {st
              ? t(st.ok ? "settings-feishubot.token_status_ok" : "settings-feishubot.token_status_failed", { when })
              : t("settings-feishubot.token_status_none")}
          </span>
        </Row>
      )}
      {otherApp && <SettingsHint caution>{t("settings-feishubot.token_switch_unpairs")}</SettingsHint>}
      {failure && <SettingsHint alert>{t("settings-feishubot.error_with", { what: t("settings-feishubot.token_test_failed"), error: failure })}</SettingsHint>}
      <div className="flex justify-end px-4 py-2.5">
        <Button
          tone={again ? "secondary" : "accent"}
          busy={testing}
          disabled={disabled || testing || !picked || !form.appID.trim()}
          onClick={() => void test()}
        >
          {again ? t("settings-feishubot.token_test_again") : t("settings-feishubot.token_test_switch")}
        </Button>
      </div>
      {!active && <p className="px-4 py-2 text-submeta leading-relaxed text-ink-3">{t("settings-feishubot.token_extension_note")}</p>}
      {larkcli && <p className="px-4 py-2 text-submeta leading-relaxed text-ink-3">{t("settings-feishubot.token_larkcli_note")}</p>}
      {view.configSecretIgnored && <SettingsHint caution>{t("settings-feishubot.token_config_secret_ignored")}</SettingsHint>}
    </>
  );
}
