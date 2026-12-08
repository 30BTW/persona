// A model id the way people read it (#26534, docs/web/web.md "Model names"): "seed-ultrafast[1m]" is "Seed Ultrafast",
// "claude-opus-5-5" is "Opus 5.5", "passthrough/<route>/gpt-6.2-sol" is "GPT-6.2 Sol". Where a model runs (a gateway's
// route, Bedrock's region and vendor, Vertex's "@date", a snapshot's date stamp) and its context window ("[1m]") are not
// part of its name; a name with capitals of its own ("GLM-4.6") is kept as written. The hub's twin is
// server/internal/modelname; both are pinned by spec/fixtures/model-names/names.json. Display only: requests always
// carry the raw id. First-screen code (the composer's pill): keep it small.

/** `id` as people read it; "" for an empty id or a placeholder such as "<synthetic>". */
export function modelDisplayName(id: string | undefined): string {
  const s = (id ?? "").trim();
  if (!s || placeholder(s)) return "";
  const base = core(s);
  if (!base) {
    const t = s.replace(/^\/+|\/+$/g, "");
    return t && t !== s ? modelDisplayName(t) : "";
  }
  const named = claude(base) ?? gpt(base);
  if (named) return named;
  if (base.toLowerCase() !== base) return base;
  return base.split(/[-_:]+/).filter(Boolean).map(word).join(" ");
}

/** The context window a trailing size marker names, in capitals ("[1m]" → "1M"); "" when the id has none. */
export function modelContextSize(id: string | undefined): string {
  return cutWindow((id ?? "").trim())[1];
}

/** Whether `answered` (what the transcript or gateway reports wrote a reply) is the model `picked`: the same model once
 *  where it runs, its window and its snapshot date are left out, a Claude tier alias and that tier's model, or a
 *  gateway's longer spelling of the same model. false when either names no model. */
export function sameModelId(picked: string | undefined, answered: string | undefined): boolean {
  const p = key(picked);
  const a = key(answered);
  if (!p || !a) return false;
  return p === a || tierOf(p, a) || tierOf(a, p) || longer(p, a) || longer(a, p);
}

function key(id: string | undefined): string {
  const s = (id ?? "").trim();
  return !s || placeholder(s) ? "" : core(s).toLowerCase();
}

function core(id: string): string {
  let s = cutWindow(id)[0];
  s = s.slice(s.lastIndexOf("/") + 1);
  if (s.startsWith("~")) s = s.slice(1);
  const at = s.toLowerCase().indexOf("anthropic.");
  if (at === 0 || (at > 1 && at <= 9 && s[at - 1] === "." && /^[a-z]+$/i.test(s.slice(0, at - 1)))) s = s.slice(at + "anthropic.".length);
  const vertex = s.lastIndexOf("@");
  if (vertex > 0) s = s.slice(0, vertex);
  s = s.replace(/-v\d+:\d+$/, "");
  return s.replace(/-\d{8}(?:-\d{1,2})?$/, (m, offset: number) => (offset > 0 ? "" : m));
}

function cutWindow(s: string): [string, string] {
  const m = /^(.+?)\s*\[(\d+(?:\.\d+)?)([km])\]$/i.exec(s);
  return m ? [m[1].trim(), m[2] + m[3].toUpperCase()] : [s, ""];
}

const TIERS = new Set(["opus", "sonnet", "haiku", "fable"]);
const cap = (s: string) => (s ? s[0].toUpperCase() + s.slice(1) : s);

function claude(s: string): string | undefined {
  const l = s.toLowerCase();
  if (TIERS.has(l)) return cap(l);
  if (!l.startsWith("claude-")) return undefined;
  const parts = l.slice("claude-".length).split("-");
  const versions = (xs: string[]) => xs.every((p) => /^\d{1,2}$/.test(p));
  if (TIERS.has(parts[0]) && versions(parts.slice(1))) return [cap(parts[0]), parts.slice(1).join(".")].filter(Boolean).join(" ");
  const last = parts[parts.length - 1];
  if (parts.length > 1 && TIERS.has(last) && versions(parts.slice(0, -1))) return `${cap(last)} ${parts.slice(0, -1).join(".")}`;
  return undefined;
}

function gpt(s: string): string | undefined {
  const l = s.toLowerCase();
  if (!l.startsWith("gpt-")) return undefined;
  const parts = l.slice(4).split("-");
  if (!parts.length || parts.some((p) => !p)) return undefined;
  return `GPT-${parts.map((p, i) => (i ? cap(p) : p)).join(" ")}`;
}

const BRANDS: Record<string, string> = { deepseek: "DeepSeek", minimax: "MiniMax", openai: "OpenAI" };

function word(w: string): string {
  if (BRANDS[w]) return BRANDS[w];
  if (/^\d[\d.]*$/.test(w) || /^o\d+$/.test(w)) return w;
  if (w.length <= 4 && /^[a-z]+$/.test(w) && !/[aeiouy]/.test(w)) return w.toUpperCase();
  if (/^\d+[bkm]$/.test(w)) return w.toUpperCase();
  return cap(w);
}

function tierOf(tier: string, model: string): boolean {
  return TIERS.has(tier) && Boolean(claude(model)?.toLowerCase().startsWith(tier));
}

const longer = (long: string, short: string) => short.includes("-") && long.endsWith(`-${short}`);

const placeholder = (s: string) => s.startsWith("<") && s.endsWith(">");

const QUALIFIER = /^(.*?)\s*[(（[]([^()（）[\]]*)[)）\]]\s*$/u;
const SIZE = /^(\d+(?:\.\d+)?)\s*([km])(?:\s*(?:context|ctx|tokens?|上下文|コンテキスト))?$/iu;

/** A name a list gives, without a trailing context-window qualifier ("Opus 5.5 (1M context)", "Opus [1m]" → "Opus 5.5",
 *  "Opus"), and the size it named ("1M"; "" when it named none). Another qualifier ("Default (recommended)") stays. */
export function withoutContextQualifier(name: string): [string, string] {
  const m = QUALIFIER.exec(name);
  const size = m && m[1].trim() ? SIZE.exec(m[2].trim()) : null;
  return size ? [m![1].trim(), `${size[1]}${size[2].toUpperCase()}`] : [name, ""];
}
