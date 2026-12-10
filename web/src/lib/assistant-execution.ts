import { markId, sessionAgent } from "./agent-kind";
import { managedProvider } from "./compatibility";
import type { Launcher, Session } from "./types";

/** Normalizes a runtime/agent identifier for assistant cross-engine comparisons, aligning with server `assistantKind`. */
export const assistantEngineId = (raw: string | undefined | null): string => {
  const id = markId(raw);
  return id === "ohmypi" ? "omp" : id;
};

/** A runtime connection cannot resume a native transcript of the same engine,
 * nor another runtime's session. Different connection identity needs staging. */
export function assistantSwitchNeeded(session: Session, target: Launcher, engine: string): boolean {
  if (session.launcher === target.name) return false;
  if (assistantEngineId(sessionAgent(session).agent || "claude") !== assistantEngineId(engine)) return true;
  if (session.launcher?.startsWith("persona_ext_") || target.name.startsWith("persona_ext_")) return true;
  const runtimeTarget = !managedProvider(target.source) && !["", "zshrc", "path", "builtin"].includes(target.source ?? "");
  if (session.source_kind === "runtime") {
    if (!runtimeTarget || session.source_instance_id !== target.source) return true;
    const launcher = session.launcher?.trim() ?? "";
    return session.source_instance_id === "agy" && launcher !== "" && launcher !== target.name;
  }
  return runtimeTarget;
}
