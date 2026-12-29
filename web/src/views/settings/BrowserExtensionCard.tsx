import { useId, useState, type ReactNode } from "react";
import { t } from "../../i18n";
import { BASE } from "../../lib/base";
import { Button, copyText } from "../../ui/atoms";
import { Group } from "./SettingsParts";
import "./browser-extension-card.css";

const FILE = "browser-extension.zip";
const EXTENSIONS_PAGE = "chrome://extensions";

export function BrowserExtensionCard({ children }: { children: ReactNode }) {
  const [showSetup, setShowSetup] = useState(false);
  const [downloading, setDownloading] = useState(false);
  const [downloadFailed, setDownloadFailed] = useState(false);
  const setupId = useId();
  const hubAddress = `${location.origin}${BASE}`;

  async function download() {
    setShowSetup(true);
    setDownloading(true);
    setDownloadFailed(false);
    try {
      const response = await fetch(`${hubAddress}/${FILE}`, {
        redirect: "error", signal: AbortSignal.timeout(15_000),
      });
      if (!response.ok) throw new Error("Extension archive unavailable");
      const file = await response.blob();
      const magic = new DataView(await file.slice(0, 4).arrayBuffer());
      // An old Hub may fall through to its SPA shell with HTTP 200.
      if (magic.byteLength !== 4 || magic.getUint32(0) !== 0x504b0304) throw new Error("Expected a ZIP archive");
      const url = URL.createObjectURL(file);
      try {
        const link = document.createElement("a");
        link.href = url;
        link.download = FILE;
        link.click();
      } finally {
        setTimeout(() => URL.revokeObjectURL(url), 1_000);
      }
    } catch {
      setDownloadFailed(true);
    } finally {
      setDownloading(false);
    }
  }

  return (
    <Group anchor="browser-extension" title={t("settings-browser-extension.title")} footer={t("settings-browser-extension.names_only")}>
      <div className="space-y-3 px-4 py-3">
        <div className="flex flex-col gap-2.5 sm:flex-row sm:items-center sm:justify-between sm:gap-3">
          <p className="min-w-0 flex-1 text-meta leading-relaxed text-ink-2">{t("settings-browser-extension.hint")}</p>
          <div className="flex shrink-0 flex-wrap items-center gap-1.5">
            <Button tone="secondary" size="sm" icon="download" className="pointer-coarse:min-h-11" busy={downloading} onClick={() => void download()}>
              {t("settings-browser-extension.download")}
            </Button>
            <Button tone="quiet" size="sm" className="pointer-coarse:min-h-11" expanded={showSetup} aria-controls={setupId} onClick={() => setShowSetup(!showSetup)}>
              {t("settings-browser-extension.setup")}
            </Button>
          </div>
        </div>
        {downloadFailed && <p role="alert" className="text-meta text-ink">{t("settings-browser-extension.download_failed")}</p>}
        <div id={setupId} hidden={!showSetup}>
          {showSetup && (
            <ol className="list-decimal space-y-2.5 border-t border-line pt-3 pl-5 text-meta leading-relaxed text-ink-2">
              <li>{t("settings-browser-extension.step_extract")}</li>
              <li className="space-y-1.5">
                <p>{t("settings-browser-extension.step_install", { page: EXTENSIONS_PAGE })}</p>
                <Button tone="secondary" size="sm" icon="copy" className="pointer-coarse:min-h-11" onClick={() => void copyText(EXTENSIONS_PAGE)}>
                  {t("settings-browser-extension.copy_chrome_page")}
                </Button>
              </li>
              <li className="space-y-1.5">
                <p>{t("settings-browser-extension.step_connect")}</p>
                <div className="flex flex-wrap items-center gap-2">
                  <code className="min-w-0 break-all rounded-control bg-inset px-2 py-1 font-mono text-label text-ink shadow-hairline select-all">
                    {hubAddress}
                  </code>
                  <Button tone="secondary" size="sm" icon="copy" className="pointer-coarse:min-h-11" onClick={() => void copyText(hubAddress)}>
                    {t("settings-browser-extension.copy_hub_address")}
                  </Button>
                </div>
              </li>
            </ol>
          )}
        </div>
      </div>
      {children}
    </Group>
  );
}
