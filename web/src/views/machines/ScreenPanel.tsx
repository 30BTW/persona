// A computer's live screen in the side panel (the owner, 2026-12-04): opened from a chat's header, as the phone opens it
// from a chat, so the conversation stays where it is. The screen-share module's own page (/screen/<machine id>,
// docs/extensions/computer-use.md "Live view") in a frame, with `#panel=1`: this header names the computer and closes it,
// the page keeps its View only / Take control and its menus. Enlarge makes the frame fill the screen (the Fullscreen
// API on the frame's box, so the connection carries on); a window of its own moves the screen there and closes the panel,
// so the Mac has one viewer, not two.
import { useEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import { useSidePanelHeader } from "../../lib/panel";
import { screenPath } from "../../lib/screen-offer";
import { useStore } from "../../lib/store";
import { IconButton } from "../../ui/atoms";
import { HeaderActions } from "../../ui/HeaderActions";
import { PanelHeader } from "../../ui/PanelHeader";

export function ScreenPanel({ mid, onClose }: { mid: string; onClose: () => void }) {
  const name = useStore((s) => s.machines.find((m) => m.id === mid)?.name) || mid;
  // under the workspace's Screen tab (#30419) the bar names the computer alone: the tab already says it is the screen
  const { compact } = useSidePanelHeader();
  const box = useRef<HTMLDivElement>(null);
  const [full, setFull] = useState(false);
  useEffect(() => {
    const changed = () => setFull(Boolean(box.current) && document.fullscreenElement === box.current);
    document.addEventListener("fullscreenchange", changed);
    return () => document.removeEventListener("fullscreenchange", changed);
  }, []);
  const canEnlarge = typeof document !== "undefined" && document.fullscreenEnabled !== false;
  const enlarge = () => {
    if (full) void document.exitFullscreen?.().catch(() => {});
    else void box.current?.requestFullscreen?.().catch(() => {});
  };
  const ownWindow = () => {
    window.open(screenPath(mid), `persona-screen-${mid}`, "popup,width=1280,height=860");
    onClose();
  };
  const src = `${screenPath(mid)}#panel=1&name=${encodeURIComponent(name)}`;
  return (
    <div className="flex min-h-0 flex-1 flex-col" data-screen-panel={mid}>
      <PanelHeader
        icon="monitor"
        title={name}
        subtitle={compact ? undefined : t("sidepanel.screen")}
        onClose={onClose}
        actions={
          <HeaderActions
            items={[{
              key: "window",
              node: <IconButton icon="external" label={t("sidepanel.screen_window")} onClick={ownWindow} />,
              menu: [{ key: "window", icon: "external", label: t("sidepanel.screen_window"), onSelect: ownWindow }],
            }]}
            menu={canEnlarge ? [{ key: "fullscreen", icon: "expand", label: t("sidepanel.screen_enlarge"), onSelect: enlarge }] : []}
            label={t("chat-chatview.more_actions")}
          />
        }
      />
      <div ref={box} className="relative min-h-0 flex-1 bg-canvas">
        <iframe
          key={src}
          title={t("sidepanel.screen_named", { name })}
          src={src}
          allow="fullscreen; clipboard-read; clipboard-write"
          className="absolute inset-0 size-full border-0"
        />
        {/* the way back from the whole screen, beside the page's own Esc */}
        {full && (
          <button
            type="button"
            onClick={enlarge}
            className="absolute right-3 bottom-3 z-10 flex h-8 items-center gap-1.5 rounded-full bg-surface px-3 text-label font-medium text-ink shadow-card hover:bg-hover"
          >
            {t("sidepanel.screen_restore")}
          </button>
        )}
      </div>
    </div>
  );
}
