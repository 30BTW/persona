// "New group" for group collaboration (#18605): a name, a topic, and the fixed role seats (architect, implementer,
// reviewer, verifier), each filled by one of the owner's Persona conversations or coding Agents, or left empty. A
// seat's id is what the owner types after @ in the group. The hub adds the owner; nothing here can add another person.
import { useMemo, useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { COLLAB_SEATS, createCollabGroup, type CollabMemberInput, type CollabSeatId } from "../../lib/collab";
import { sessionTitle } from "../../lib/format";
import { useStore } from "../../lib/store";
import type { Session } from "../../lib/types";
import { Button, Dialog } from "../../ui/atoms";

/** One Agent a seat can take: a Persona conversation, or a coding Agent's session. */
export interface SeatCandidate {
  key: string;
  label: string;
  kind: "persona" | "coding";
  machine: string;
  session: string;
}

const SEAT_LABEL: Record<CollabSeatId, () => string> = {
  architect: () => t("messages.collab_seat_architect"),
  implementer: () => t("messages.collab_seat_implementer"),
  reviewer: () => t("messages.collab_seat_reviewer"),
  verifier: () => t("messages.collab_seat_verifier"),
};

/** The candidates for a seat: the assistant's conversations, then live coding Agents. */
export function seatCandidates(conversations: readonly Session[], sessions: Record<string, Session[]>): SeatCandidate[] {
  const out: SeatCandidate[] = [];
  const seen = new Set<string>();
  const add = (s: Session, kind: SeatCandidate["kind"]) => {
    const key = `${kind}:${s.machine_id}/${s.session_id}`;
    if (seen.has(key)) return;
    seen.add(key);
    out.push({ key, kind, label: sessionTitle(s), machine: s.machine_id, session: s.session_id });
  };
  for (const s of conversations) add(s, "persona");
  const persona = new Set(conversations.map((s) => `${s.machine_id}/${s.session_id}`));
  for (const list of Object.values(sessions)) {
    for (const s of list) if (!persona.has(`${s.machine_id}/${s.session_id}`)) add(s, "coding");
  }
  return out;
}

/** The member a filled seat becomes. */
export function seatMember(seat: (typeof COLLAB_SEATS)[number], c: SeatCandidate): CollabMemberInput {
  const name = `${SEAT_LABEL[seat.id]()} · ${c.label}`;
  return c.kind === "persona"
    ? { participant_id: seat.id, display_name: name, kind: "persona_agent", role: seat.role,
        binding: { endpoint_kind: "persona_conversation", conversation_id: c.session } }
    : { participant_id: seat.id, display_name: name, kind: "coding_agent", role: seat.role,
        binding: { endpoint_kind: "coding_a2a", agent_ref: { machine: c.machine, session: c.session } } };
}

const EMPTY: Session[] = [];
const NO_SESSIONS: Record<string, Session[]> = {};

export function CollabGroupModal({ open, onClose, onCreated }: { open: boolean; onClose: () => void; onCreated: (groupId: string) => void }) {
  const conversations = useStore((s) => s.assistant?.conversations ?? EMPTY);
  const sessions = useStore((s) => s.sessions ?? NO_SESSIONS);
  const candidates = useMemo(() => seatCandidates(conversations, sessions), [conversations, sessions]);
  const [name, setName] = useState("");
  const [topic, setTopic] = useState("");
  const [seats, setSeats] = useState<Partial<Record<CollabSeatId, string>>>({});
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  const members = COLLAB_SEATS.flatMap((seat) => {
    const c = candidates.find((x) => x.key === seats[seat.id]);
    return c ? [seatMember(seat, c)] : [];
  });
  const canCreate = name.trim() !== "" && members.length > 0 && !busy;

  const create = async () => {
    if (!canCreate) return;
    setBusy(true);
    setError("");
    try {
      const d = await createCollabGroup({ name: name.trim(), topic: topic.trim() || undefined, members });
      setName("");
      setTopic("");
      setSeats({});
      onCreated(d.group.id);
    } catch (e) {
      setError(errorText(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={t("messages.collab_new_group")}
      width={520}
      footer={(
        <div className="flex justify-end gap-2">
          <Button tone="secondary" onClick={onClose}>{t("messages.collab_cancel")}</Button>
          <Button tone="primary" busy={busy} disabled={!canCreate} onClick={() => void create()}>{t("messages.collab_create")}</Button>
        </div>
      )}
    >
      <div className="flex flex-col gap-3">
        <label className="flex flex-col gap-1">
          <span className="text-submeta text-ink-2">{t("messages.collab_group_name")}</span>
          <input
            value={name}
            onChange={(e) => setName(e.target.value)}
            className="rounded-control bg-field px-3 py-2 text-tree-row text-ink outline-none placeholder:text-ink-3"
            placeholder={t("messages.collab_group_name_placeholder")}
          />
        </label>
        <label className="flex flex-col gap-1">
          <span className="text-submeta text-ink-2">{t("messages.collab_group_topic")}</span>
          <input
            value={topic}
            onChange={(e) => setTopic(e.target.value)}
            className="rounded-control bg-field px-3 py-2 text-tree-row text-ink outline-none placeholder:text-ink-3"
          />
        </label>
        <div className="flex flex-col gap-2">
          <span className="text-submeta text-ink-2">{t("messages.collab_seats")}</span>
          {COLLAB_SEATS.map((seat) => (
            <label key={seat.id} className="flex items-center gap-2" data-collab-seat={seat.id}>
              <span className="w-28 shrink-0 truncate text-tree-row text-ink">{SEAT_LABEL[seat.id]()}</span>
              <span className="w-24 shrink-0 truncate text-submeta text-ink-3">@{seat.id}</span>
              <select
                value={seats[seat.id] ?? ""}
                onChange={(e) => setSeats((s) => ({ ...s, [seat.id]: e.target.value || undefined }))}
                aria-label={SEAT_LABEL[seat.id]()}
                className="min-w-0 flex-1 rounded-control bg-field px-2 py-1.5 text-tree-row text-ink outline-none"
              >
                <option value="">{t("messages.collab_seat_empty")}</option>
                {candidates.map((c) => (
                  <option key={c.key} value={c.key}>
                    {c.kind === "persona" ? t("messages.collab_candidate_persona", { name: c.label }) : t("messages.collab_candidate_coding", { name: c.label })}
                  </option>
                ))}
              </select>
            </label>
          ))}
          <p className="text-submeta text-ink-3">{t("messages.collab_seats_hint")}</p>
        </div>
        {error && <p className="text-submeta text-red">{error}</p>}
      </div>
    </Dialog>
  );
}
