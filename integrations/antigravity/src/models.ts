import { execFile, type ExecFileException } from "node:child_process";
import { promisify, stripVTControlCharacters } from "node:util";
import { fileSignInEnv } from "./sign-in.js";

const run = promisify(execFile);
const EFFORTS = ["low", "medium", "high", "xhigh", "max"] as const;
export const EFFORT_SUFFIX = new RegExp(`-(${EFFORTS.join("|")})$`);
const ORCHESTRATOR_MODEL_RE = /^gemini-(?:pro-)?orchestrator(?:-([a-z0-9-]+))?$/i;
const SIGNIN_CORE_PATTERN =
  String.raw`\b(?:signed out|logged out|not signed in|not logged in|(?:log|sign)[ -]?in required|please (?:sign|log)[ -]?in|auth(?:entication)?[ _-]required|unauthenticated|401\s+unauthorized|invalid_grant|re-?authenticat\w*|refresh[ _-]?token\b.*\b(?:expired|revoked|invalid)|(?:expired|revoked|invalid) refresh[ _-]?token|revoked\b.*\b(?:log[ -]?in|credentials?))\b`;
const SIGNIN_STDERR_RE = new RegExp(
  `${SIGNIN_CORE_PATTERN}|flowName=GlifWebSignIn|/auth_success_gemini\\b`,
  "i",
);
const SIGNIN_DETAIL_RE = new RegExp(SIGNIN_CORE_PATTERN, "i");
export const SIGNIN_TIMEOUT = "agy_signin_timeout";

export interface RawModelEntry {
  modelId?: unknown;
  id?: unknown;
  name?: string;
  context_window?: number;
}

export interface OrchestratorSpec {
  default_planner?: string;
  default_executor?: string;
}

export interface MappedModel {
  id: string;
  name: string;
  default: boolean;
  efforts: string[];
  orchestrator?: OrchestratorSpec;
  default_effort?: string;
  context_window?: number;
}

export interface DiscoveryProxy {
  check(): Promise<void> | never;
  command(
    bin: string,
    args: string[],
    env: Record<string, string | undefined>,
  ): { bin: string; args: string[]; env: Record<string, string | undefined> };
}

export interface DiscoverModelsOptions {
  env?: NodeJS.ProcessEnv | Record<string, string | undefined>;
  timeout?: number;
  signal?: AbortSignal;
  args?: readonly string[];
  keep?: (id: string) => boolean;
  proxy?: DiscoveryProxy;
}

export function isOrchestratorModel(id: unknown): boolean {
  return typeof id === "string" && ORCHESTRATOR_MODEL_RE.test(id.trim());
}

function inferOrchestratorSpec(variant: string, seen: ReadonlySet<string>): OrchestratorSpec | undefined {
  function pick(family: string) {
    for (const suffix of ["-high", "-max", "-xhigh", "-medium", "-low", ""]) {
      const id = "gemini-4-" + family + suffix;
      if (seen.has(id)) return id;
    }
    return undefined;
  }
  const default_planner = pick(variant.toLowerCase());
  const default_executor = pick("hydrogen");
  if (!default_planner && !default_executor) return undefined;
  return { ...(default_planner && { default_planner }), ...(default_executor && { default_executor }) };
}

/**
 * The catalog entry a settings.json `model` value names: an exact ID, else an exact display name, else the one ID the
 * label's words spell. agy keeps accepting an older label after its catalog renames a model ("Gemini 4 Neon (XHigh)"
 * for "Gemini Neon (XHigh)", ID gemini-4-neon-xhigh), and settings.json can still hold that label. No match, or a
 * display name or spelling shared by two entries, is undefined: the value names no model agy accepts by ID.
 */
export function findConfiguredModel<T extends { id: string; name?: string }>(
  entries: readonly T[],
  value: unknown,
): T | undefined {
  if (typeof value !== "string" || !value.trim()) return undefined;
  const configured = value.trim();
  const byId = entries.find((entry) => entry.id === configured);
  if (byId) return byId;
  const named = entries.filter((entry) => entry.name === configured);
  const slug = configured.toLowerCase().match(/[a-z0-9]+/g)?.join("-");
  const matches = named.length || !slug ? named : entries.filter((entry) => entry.id.toLowerCase() === slug);
  return matches.length === 1 ? matches[0] : undefined;
}

function validWindow(size = 0): boolean {
  return Number.isSafeInteger(size) && size >= 1024;
}

export function mapModels(entries: readonly RawModelEntry[], configured = ""): MappedModel[] {
  const seen = new Set<string>();
  const models = entries.flatMap((entry) => {
    const id = entry?.modelId || entry?.id;
    if (typeof id !== "string" || !id || seen.has(id)) return [];
    seen.add(id);
    const { context_window } = entry;
    return [{ id, name: entry.name || id, ...(validWindow(context_window) && { context_window }) }];
  });
  const selected = findConfiguredModel(models, configured)?.id;
  return models.map((model) => {
    const result: MappedModel = { ...model, default: model.id === selected, efforts: [] };
    const match = ORCHESTRATOR_MODEL_RE.exec(model.id.trim());
    if (match) {
      const spec = inferOrchestratorSpec(match[1] || "carbon", seen);
      if (spec) result.orchestrator = spec;
    } else {
      const [base, effort] = model.id.split(EFFORT_SUFFIX);
      result.efforts = EFFORTS.filter((level) => seen.has(base + "-" + level));
      if (effort) result.default_effort = effort;
    }
    return result;
  });
}

function catalogContextWindow(column: string): number | undefined {
  const match = /^(?:(?:context(?:_window)?|window|ctx)\s*[:=]\s*)?(\d+)(?:\.(\d+))?([km])?(?:\s*tokens)?$/i.exec(
    column.trim().replace(/[,_](?=\d)/g, ""),
  );
  if (!match) return undefined;
  const [, whole, fraction = "", unit] = match;
  // Shift the point before conversion, rejecting any nonzero sub-token digits.
  const places = !unit ? 0 : /k/i.test(unit) ? 3 : 6;
  if (/[1-9]/.test(fraction.slice(places))) return undefined;
  return Number(whole + fraction.slice(0, places).padEnd(places, "0"));
}

export async function discoverModels(
  bin: string,
  { env = process.env, timeout = 25e3, signal, args = [], keep, proxy }: DiscoverModelsOptions = {},
): Promise<MappedModel[]> {
  signal?.throwIfAborted();
  const childArgs = [...args, "models"];
  const childEnv: Record<string, string | undefined> = {
    ...env,
    ...fileSignInEnv(env),
    AGY_CLI_DISABLE_AUTO_UPDATE: "true",
  };
  if (proxy) {
    await proxy.check();
    signal?.throwIfAborted();
  }
  const launch = proxy ? proxy.command(bin, childArgs, childEnv) : { bin, args: childArgs, env: childEnv };

  const killSignal = "SIGKILL";
  const probe = run(launch.bin, launch.args, {
    env: launch.env,
    windowsHide: true,
    timeout,
    killSignal,
    maxBuffer: 1024 * 1024,
  });
  // execFile's timeout honors killSignal, but its AbortSignal path sends SIGTERM.
  const abort = (): void => {
    probe.child.stdout?.destroy();
    probe.child.stderr?.destroy();
    probe.child.kill(killSignal);
  };
  signal?.addEventListener("abort", abort, { once: true });
  let stdout: string;
  try {
    ({ stdout } = await probe);
  } catch (error) {
    signal?.throwIfAborted();
    const err = error as ExecFileException & { stderr?: string };
    // Windows reports an exit code for killed children. Buffer and abort errors carry string codes.
    const timedOut = Boolean(err.killed) && (err.code === null || typeof err.code === "number");
    const status = err.signal ? `signal ${err.signal}` : typeof err.code === "number" ? `exit code ${err.code}` : err.code;
    const duration = timeout < 1000 ? `${timeout} ms` : `${timeout / 1000} s`;
    let message = timedOut
      ? `agy models did not answer within ${duration}: the Antigravity CLI sign-in may have expired. Run agy once on this computer to sign in again.`
      : `agy models failed (${status ?? "unknown status"})`;

    let detail = stripVTControlCharacters(err.stderr ?? "").replace(/[\s\x00-\x1f\x7f]+/g, " ").trim();
    const key = String(env.GEMINI_API_KEY ?? "").trim();
    if (key) detail = detail.replaceAll(key, "***");
    const authRequired = !timedOut && SIGNIN_STDERR_RE.test(detail);
    if (detail.length > 200) detail = `…${detail.slice(-199)}`;
    if (authRequired && !SIGNIN_DETAIL_RE.test(detail)) message += ": sign-in required";
    if (detail) message += `; stderr: ${detail}`;
    throw Object.assign(new Error(message), {
      code: timedOut ? SIGNIN_TIMEOUT : err.code,
      ...(authRequired ? { authRequired: true } : {}),
    });
  } finally {
    signal?.removeEventListener("abort", abort);
  }
  signal?.throwIfAborted();
  const entries = stripVTControlCharacters(stdout).split(/\r?\n/).flatMap((line) => {
    // trimStart strips the BOM but preserves a trailing empty name.
    const [id, name, ...extra] = line.trimStart().split(/\t+/);
    if (!id || name === undefined || /\s/.test(id)) return [];
    // Multiple tabs align names unless the first value is itself a window.
    const unnamed = /^\s*\S+\t\t/.test(line) && validWindow(catalogContextWindow(name));
    if (unnamed) extra.unshift(name);
    return [{ id, name: unnamed ? id : name.trim(), context_window: extra.map(catalogContextWindow).find(validWindow) }];
  });
  const kept = typeof keep === "function" ? entries.filter((entry) => keep(entry.id)) : entries;
  if (!entries.length) throw new Error("agy models returned no models");
  if (!kept.length) throw new Error("agy models lists nothing the provider serves");
  return mapModels(kept);
}
