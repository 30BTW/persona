import { randomBytes } from "node:crypto";
import { closeSync, constants, lstatSync, mkdirSync, openSync, readFileSync, renameSync, rmSync, statSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const SESSION_STATE = ".persona-session.json";
const UUID = /^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/i;
const OPTIONAL_STRING_KEYS = ["model", "explicit_model", "title", "supervision_policy", "origin"] as const;

export interface SessionIdentity {
  runtime: string;
  launcher: string;
  prefix: string;
}

export interface SessionStateInput {
  created_at: number;
  cwd: string;
  awaiting_first_message: boolean;
  assistant: boolean;
  deferred: boolean;
  model?: string;
  explicit_model?: string;
  title?: string;
  supervision_policy?: string;
  origin?: string;
  inbox_policy?: Record<string, unknown> | null;
  mode_info?: Record<string, unknown> | null;
  [key: string]: unknown;
}

export interface PersistedSessionState extends SessionStateInput, SessionIdentity {
  version: 1;
  raw_id: string;
}

export interface SessionStateStore {
  read(rawId: string): PersistedSessionState | undefined;
  write(rawId: string, state: SessionStateInput): void;
}

function isPlainObject(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

// Only explicit Persona starts get this marker. A native summary or an empty brain directory is not ownership.
export function createSessionStateStore(agyDir: string, identity: SessionIdentity): SessionStateStore {
  function directory(rawId: string, create = false): string {
    if (!UUID.test(rawId)) throw new Error("Invalid Persona native session id");
    if (create) mkdirSync(agyDir, { recursive: true, mode: 0o700 });
    if (!statSync(agyDir).isDirectory()) throw new Error("Invalid Antigravity configuration directory");
    let dir = agyDir;
    for (const part of ["brain", rawId]) {
      dir = join(dir, part);
      if (create) {
        try {
          mkdirSync(dir, { mode: 0o700 });
        } catch (error) {
          if ((error as NodeJS.ErrnoException | null)?.code !== "EEXIST") throw error;
        }
      }
      if (!lstatSync(dir).isDirectory()) throw new Error("Invalid Persona session directory");
    }
    return dir;
  }

  return {
    read(rawId: string): PersistedSessionState | undefined {
      try {
        const file = join(directory(rawId), SESSION_STATE);
        if (!lstatSync(file).isFile()) return undefined;
        const parsed: unknown = JSON.parse(readFileSync(file, "utf8"));
        if (!isPlainObject(parsed)) return undefined;
        if (
          parsed.version !== 1 ||
          parsed.raw_id !== rawId ||
          parsed.runtime !== identity.runtime ||
          parsed.launcher !== identity.launcher ||
          parsed.prefix !== identity.prefix ||
          typeof parsed.created_at !== "number" ||
          !Number.isFinite(parsed.created_at) ||
          parsed.created_at <= 0 ||
          typeof parsed.cwd !== "string" ||
          !parsed.cwd ||
          typeof parsed.awaiting_first_message !== "boolean" ||
          typeof parsed.assistant !== "boolean" ||
          typeof parsed.deferred !== "boolean" ||
          OPTIONAL_STRING_KEYS.some((key) => parsed[key] !== undefined && typeof parsed[key] !== "string") ||
          (parsed.inbox_policy != null && !isPlainObject(parsed.inbox_policy)) ||
          (parsed.mode_info != null && !isPlainObject(parsed.mode_info))
        ) {
          return undefined;
        }
        return parsed as unknown as PersistedSessionState;
      } catch {
        /* An absent or damaged marker never promotes a native internal session. */
        return undefined;
      }
    },
    write(rawId: string, state: SessionStateInput): void {
      const dir = directory(rawId, true);
      const temp = join(dir, `${SESSION_STATE}.${process.pid}.${randomBytes(8).toString("hex")}`);
      try {
        const fd = openSync(
          temp,
          constants.O_WRONLY | constants.O_CREAT | constants.O_EXCL | constants.O_NOFOLLOW,
          0o600,
        );
        try {
          writeFileSync(fd, `${JSON.stringify({ ...state, ...identity, raw_id: rawId, version: 1 })}\n`);
        } finally {
          closeSync(fd);
        }
        renameSync(temp, join(dir, SESSION_STATE));
      } finally {
        rmSync(temp, { force: true });
      }
    },
  };
}

export { SESSION_STATE };
