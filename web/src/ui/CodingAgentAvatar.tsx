// Contact-style coding Agent avatar with a compact circular outlined hosting-engine corner badge.
// Keeps the main model/vendor mark centered, places the hosting engine logo at the bottom-right corner, and reserves
// the top-right corner for live status or remote-host indicators so none overlap.
import type { Machine, StatusMarkState } from "../lib/types";
import type { CodingAgentAvatarSession } from "../lib/coding-agent-avatar";
import { codingAgentLetter } from "../lib/coding-agent-letter";
import { useAgentEngineBadgeShown, useAgentIconBackdrop } from "../lib/agent-avatar-style";
import { onDemand } from "../lib/on-demand";
import { AgentMark, agentMarkFile, RemoteSignal } from "./AgentMark";
import { StatusMark } from "./StatusMark";
import { cx } from "./atoms";
import { useMarkFailed } from "./mark-file";

/** The vendor and engine tables and the engine badge (ui/coding-agent-avatar-parts.tsx): loaded with the first avatar.
 *  Until they are in, an avatar draws its letter, then its mark and badge (#18057). */
export const avatarParts = onDemand(() => import("./coding-agent-avatar-parts"));

export interface CodingAgentAvatarStatus {
  state: StatusMarkState;
  awaiting?: boolean;
  finished?: boolean;
  waiting?: boolean;
  starting?: boolean;
}

export type CodingAgentAvatarRing = "page" | "canvas" | "surface";

export const AVATAR_RING: Record<CodingAgentAvatarRing, [ring: string, bg: string, color: string]> = {
  page: ["ring-page", "bg-page", "var(--page)"],
  canvas: ["ring-canvas", "bg-canvas", "var(--canvas)"],
  surface: ["ring-surface", "bg-surface", "var(--surface)"],
};

export interface CodingAgentAvatarProps {
  session: CodingAgentAvatarSession;
  size?: number;
  markSize?: number;
  ring?: CodingAgentAvatarRing;
  status?: CodingAgentAvatarStatus;
  remote?: boolean;
  showEngineBadge?: boolean;
  machine?: Pick<Machine, "engines">;
  decorative?: boolean;
  className?: string;
}

export function CodingAgentAvatar({
  session,
  size = 40,
  markSize,
  ring = "page",
  status,
  remote,
  showEngineBadge = true,
  machine,
  decorative,
  className,
}: CodingAgentAvatarProps) {
  const parts = avatarParts.useModule();
  const backdrop = useAgentIconBackdrop();
  const engineBadgePref = useAgentEngineBadgeShown();
  const effectiveShowBadge = showEngineBadge && engineBadgePref;
  const avatar = parts ? parts.resolveCodingAgentAvatar(session) : codingAgentLetter(session);
  const engine = parts && effectiveShowBadge ? parts.resolveHostingEngine(session, machine) : null;
  const label = parts ? parts.codingAgentAvatarLabel(avatar, engine) : avatar.label;
  const EngineGlyph = parts?.HostingEngineBadge;
  // a mark whose file cannot load draws the avatar's letter, as before the tables are in (ui/mark-file.ts)
  const mark = useMarkFailed(avatar.mark ? agentMarkFile(avatar.mark) : undefined) ? null : avatar.mark;
  const inner = markSize ?? Math.round(size * 0.84);
  const circle = backdrop === "circle";
  const glyphSize = circle ? Math.max(10, Math.round(inner * 0.72)) : inner;
  const badge = Math.max(8, Math.min(16, Math.round(size * 0.48)));
  const tile = Math.round(glyphSize * 0.92);
  const stBox = size >= 36 ? 14 : 12;
  const badgePos = size <= 20 ? "-right-0.5 -bottom-0.5" : "-right-1 -bottom-0.5";
  const [ringCls, bgCls] = AVATAR_RING[ring];
  const a11y = decorative ? { "aria-hidden": true as const } : { role: "img" as const, "aria-label": label };

  return (
    <span
      title={decorative ? undefined : label}
      data-coding-agent-avatar={mark ?? "letter"}
      data-hosting-engine={engine?.id}
      data-avatar-backdrop={circle ? "circle" : undefined}
      className={cx("relative inline-flex shrink-0 items-center justify-center select-none text-ink-3", className)}
      style={{ width: size, height: size }}
    >
      <span
        {...a11y}
        className={cx(
          "flex size-full items-center justify-center text-ink",
          circle && "rounded-full bg-surface shadow-hairline",
        )}
      >
        {mark ? (
          <AgentMark agent={mark} size={glyphSize} decorative className="text-ink" />
        ) : (
          <span
            aria-hidden
            data-agent-mark="letter"
            className={cx(
              "flex items-center justify-center font-semibold leading-none text-ink-2",
              circle ? "rounded-full" : "bg-hover",
            )}
            style={{
              width: tile,
              height: tile,
              ...(circle ? {} : { borderRadius: Math.max(3, Math.round(glyphSize * 0.28)) }),
              fontSize: Math.max(9, Math.round(glyphSize * 0.62)),
            }}
          >
            {avatar.letter}
          </span>
        )}
      </span>

      {status && (
        <span
          data-avatar-status={status.state}
          className={cx("absolute -top-0.5 -right-0.5 z-10 flex items-center justify-center rounded-full", bgCls, size >= 32 ? "ring-2" : "ring-1", ringCls)}
          style={{ width: stBox, height: stBox }}
        >
          <StatusMark state={status.state} size="sm" awaiting={status.awaiting} finished={status.finished} waiting={status.waiting} starting={status.starting} />
        </span>
      )}

      {remote && !status && <RemoteSignal size={size} />}

      {EngineGlyph && engine && <EngineGlyph engine={engine} size={badge} ring={ring} decorative className={cx("absolute", badgePos, "z-10")} />}
    </span>
  );
}
