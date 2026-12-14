import type { TodoAgent } from "../lib/todos";
import type { Session } from "../lib/types";
import { t } from "../i18n";
import {
  normalizeRoleSlot,
  SLOT_TO_RPG_ROLE,
  useRoleIconSrc,
  type RoleIconId,
  type RoleIconSlot,
} from "../lib/role-icons";
import { cx } from "./atoms";

const ROLE_SLOT_LABEL_KEY: Record<RoleIconSlot, Parameters<typeof t>[0]> = {
  main_chat: "settings-labs.rpg_role_wizard",
  direction_lead: "settings-labs.rpg_role_wraith",
  task_leader: "settings-labs.rpg_role_orc",
  worker: "settings-labs.rpg_role_goblin",
  subagent: "settings-labs.rpg_role_skeleton",
  supervision: "settings-labs.rpg_role_watcher_eye",
  scheduled_task: "settings-labs.rpg_role_courier",
};

export function rpgRoleLabel(role: RoleIconId): string {
  return t(ROLE_SLOT_LABEL_KEY[normalizeRoleSlot(role)]);
}

export function RpgRoleIcon({
  role,
  size = 16,
  className,
  title,
  decorative = false,
}: {
  role: RoleIconId;
  size?: number;
  className?: string;
  title?: string;
  decorative?: boolean;
}) {
  const slot = normalizeRoleSlot(role);
  const rpgRole = SLOT_TO_RPG_ROLE[slot];
  const src = useRoleIconSrc(slot);
  const label = title ?? rpgRoleLabel(slot);
  const framePadding = size <= 16 || size >= 24 ? "p-[1px]" : "p-[1.5px]";
  return (
    <img
      src={src}
      width={size}
      height={size}
      alt={decorative ? "" : label}
      aria-hidden={decorative || undefined}
      title={label}
      decoding="async"
      draggable={false}
      data-rpg-role={rpgRole}
      data-role-slot={slot}
      style={{ width: size, height: size, imageRendering: "auto" }}
      className={cx(
        "box-border inline-block shrink-0 select-none rounded-tile bg-ink/[0.03] object-contain dark:bg-ink/[0.07] dark:ring-1 dark:ring-inset dark:ring-line/70",
        framePadding,
        className,
      )}
    />
  );
}

export function isTaskLeaderSession(session?: Partial<Session>): boolean {
  return session?.space_role === "leader" || (session?.children?.workers ?? 0) > 0;
}

export function isSubagentSession(session?: Partial<Session>, spawned = false): boolean {
  if (!session || isTaskLeaderSession(session) || session.space_role === "worker" || session.folded_as) return false;
  return Boolean(session.is_subagent || session.subagent_origin || session.folded_under || session.parent_session_id || spawned);
}

export function sessionRpgRole(session?: Partial<Session>, spawned = false): "orc" | "goblin" | "skeleton" {
  if (isTaskLeaderSession(session)) return "orc";
  return isSubagentSession(session, spawned) ? "skeleton" : "goblin";
}

export function taskRpgRole(lead?: Partial<Session>, agents?: readonly TodoAgent[], hasSubtasks = false): "orc" | "goblin" {
  const delegated = agents?.some((a) => a.session_id && !a.released_at && a.source === "space");
  return isTaskLeaderSession(lead) || hasSubtasks || delegated ? "orc" : "goblin";
}
