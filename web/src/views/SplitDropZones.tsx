// The two places a session dragged over a single chat can be dropped to split the view with it (App.tsx
// SingleChatSplitDropDock draws them for the drag): off the first screen, in a chunk app-after-render.ts asks for right
// after the first render (after-paint.tsx).
import { useState } from "react";
import { t } from "../i18n";
import { navigate } from "../lib/router";
import { endSplitDrag, useSplitDragPointer } from "../lib/split-drag";
import { readSplitDragPayload } from "../lib/split-drop";
import { cx } from "../ui/atoms";

export function SplitDropZones({ mid, sid }: { mid: string; sid: string; onClose: () => void }) {
  const [zone, setZone] = useState<"right" | "bottom" | null>(null);
  const pointer = useSplitDragPointer();
  const activeZone = zone ?? (pointer?.kind === "chat-zone" ? pointer.zone : null);

  const dropTo = (region: "right" | "bottom") => (e: React.DragEvent) => {
    e.preventDefault();
    e.stopPropagation();
    const payload = readSplitDragPayload(e.dataTransfer);
    setZone(null);
    endSplitDrag();
    if (!payload || payload.kind !== "session") return;
    void import("../lib/split-stage")
      .then((m) => {
        m.splitWithTwoSessions(
          { mid, sid },
          {
            mid: payload.mid,
            sid: payload.sid,
            ...(payload.assistant ? { assistant: true } : {}),
            ...(payload.title ? { title: payload.title } : {}),
          },
          region,
        );
        navigate({ name: "split" });
      })
      .catch(() => {
        navigate({ name: "split" });
      });
  };

  return (
    <div data-chat-split-drop-dock data-chat-split-mid={mid} data-chat-split-sid={sid} className="pointer-events-none absolute inset-0 z-30">
      <div
        data-chat-split-drop="right"
        onDragOver={(e) => {
          e.preventDefault();
          e.dataTransfer.dropEffect = "move";
          setZone("right");
        }}
        onDragLeave={() => setZone((z) => (z === "right" ? null : z))}
        onDrop={dropTo("right")}
        className={cx(
          "pointer-events-auto absolute inset-y-3 right-3 flex items-center justify-center rounded-card border-2 border-dashed transition-all",
          activeZone === "right"
            ? "w-1/2 border-accent-ink bg-ai-tint backdrop-blur-sm"
            : "w-32 border-accent-ink/60 bg-surface/90 backdrop-blur-sm",
        )}
      >
        <span className="rounded-control border border-line bg-surface px-2.5 py-1 text-center text-xs font-medium text-ink shadow-card">
          {t("app.split_drop_right")}
        </span>
      </div>
      <div
        data-chat-split-drop="bottom"
        onDragOver={(e) => {
          e.preventDefault();
          e.dataTransfer.dropEffect = "move";
          setZone("bottom");
        }}
        onDragLeave={() => setZone((z) => (z === "bottom" ? null : z))}
        onDrop={dropTo("bottom")}
        className={cx(
          "pointer-events-auto absolute bottom-3 left-3 flex items-center justify-center rounded-card border-2 border-dashed transition-all",
          activeZone === "bottom"
            ? "right-3 h-1/2 border-accent-ink bg-ai-tint backdrop-blur-sm"
            : "right-40 h-24 border-accent-ink/60 bg-surface/90 backdrop-blur-sm",
        )}
      >
        <span className="rounded-control border border-line bg-surface px-2.5 py-1 text-center text-xs font-medium text-ink shadow-card">
          {t("app.split_drop_bottom")}
        </span>
      </div>
    </div>
  );
}
