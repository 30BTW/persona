import { ExtError, noContribution, unknownMethod, withExactParams, type ExactJSON, type Handler } from "@persona/extension";
import { canonicalShowURL, clip, filterArg, httpsURL, matchesShow, podcastID, queryText, ReadError, type Episode, type Show } from "./model.ts";
import { errorText, fmt, readTime, textsFor } from "./i18n.ts";
import { budget, checkSignal, Podcasts } from "./service.ts";
import type { Storage } from "./store.ts";
export function toolsFor(locale = "en") {
  const t = textsFor(locale);
  return [
    { name: "podcasts_search", description: t.toolSearch, input_schema: { type: "object", required: ["query"], properties: { query: { type: "string", description: t.query }, limit: { type: "integer", minimum: 1, maximum: 30, description: t.limit } } } },
    { name: "podcasts_episodes", description: t.toolEpisodes, input_schema: { type: "object", required: ["show"], properties: { show: { type: "integer", minimum: 1, maximum: 2_000_000_000_000, description: t.show }, limit: { type: "integer", minimum: 1, maximum: 30, description: t.limit } } } },
    { name: "podcasts_subscriptions", description: t.toolSubscriptions, input_schema: { type: "object", properties: { query: { type: "string", description: t.subQuery }, genre: { type: "string", description: t.subGenre }, limit: { type: "integer", minimum: 1, maximum: 50, description: t.subLimit } } } },
  ];
}
export const tools = toolsFor();
function showLine(show: Show, index: number): string {
  return `${index + 1}. ${clip(show.title, 300)}\n   ${[show.publisher, show.genre, show.episodes === undefined ? "" : `${show.episodes} episodes`].filter(Boolean).join(" · ")}\n   ${show.url}\n   Podcast ID: ${show.id}${show.feedURL ? `\n   Publisher RSS: ${show.feedURL}` : ""}`;
}
function episodeLine(episode: Episode, index: number): string {
  return `${index + 1}. ${clip(episode.title, 300)}\n   ${[episode.at ?? "Date not supplied", episode.minutes === undefined ? "" : `${episode.minutes} min`].filter(Boolean).join(" · ")}\n   ${episode.url}\n   Episode ID: ${episode.id}${episode.description ? `\n   ${clip(episode.description, 2000)}` : ""}`;
}
function subscriptionLine(show: Show, index: number): string {
  const id = podcastID(show.id);
  const url = httpsURL(show.url) ?? canonicalShowURL(id), feed = httpsURL(show.feedURL);
  return `${index + 1}. ${clip(show.title, 300)}\n   ${[show.publisher, show.genre].filter(Boolean).join(" · ")}\n   ${url}\n   Podcast ID: ${id}${feed ? `\n   Publisher RSS: ${feed}` : ""}`;
}
function argsFrom(raw: unknown, exact?: ExactJSON): Record<string, unknown> {
  if (exact) {
    const trimmed = exact.raw.trim();
    if (trimmed === "null") return {};
    if (!trimmed.startsWith("{")) throw new ReadError("invalid");
    const args: Record<string, unknown> = {};
    for (const field of ["query", "genre"] as const) {
      for (const token of exact.fieldValues(field)) {
        if (token.raw === "null") { delete args[field]; continue; }
        if (!token.raw.startsWith('"')) throw new ReadError("invalid");
        let value: unknown;
        try { value = JSON.parse(token.raw); } catch { throw new ReadError("invalid"); }
        if (typeof value !== "string") throw new ReadError("invalid");
        args[field] = value;
      }
    }
    for (const field of ["limit", "show"] as const) {
      let has = false;
      let parsed = 0n;
      for (const token of exact.fieldValues(field)) {
        if (token.raw === "null") { has = false; parsed = 0n; continue; }
        try { parsed = token.int64(parsed); } catch { throw new ReadError("invalid"); }
        has = true;
      }
      if (has) args[field] = parsed;
    }
    return args;
  }
  if (raw == null) return {};
  if (typeof raw !== "object" || Array.isArray(raw)) throw new ReadError("invalid");
  const value = raw as Record<string, unknown>;
  for (const key of ["query", "genre"] as const) if (value[key] != null && typeof value[key] !== "string") throw new ReadError("invalid");
  for (const key of ["limit", "show"] as const) if (value[key] != null && (typeof value[key] !== "number" || !Number.isSafeInteger(value[key]))) throw new ReadError("invalid");
  return value;
}
function limit(value: unknown, most = 30, fallback = 10): number {
  if (value == null) return fallback;
  if (typeof value === "bigint") {
    if (value < 1n || value > BigInt(most)) throw new ReadError("invalid");
    return Number(value);
  }
  if (typeof value !== "number" || !Number.isSafeInteger(value) || value < 1 || value > most) throw new ReadError("invalid");
  return value;
}
export async function callTool(service: Podcasts, name: string, raw: unknown = {}, signal?: AbortSignal, exact?: ExactJSON, store?: Storage): Promise<string> {
  if (name !== "podcasts_search" && name !== "podcasts_episodes" && name !== "podcasts_subscriptions") throw unknownMethod(`connector.tools.${name}`);
  const args = argsFrom(raw, exact), t = textsFor(service.locale), request = budget(signal, service.limits.tool);
  try {
    if (name === "podcasts_search") {
      const query = queryText(args.query);
      const result = await service.search(query, limit(args.limit), false, request.signal);
      const stale = result.stale ? `\n${errorText(result.stale, service.locale)} · ${fmt(t.readAt, { at: readTime(result.at, "Local", service.locale) })}` : "";
      return clip((result.shows.length ? result.shows.map(showLine).join("\n").trim() : fmt(t.results, { query }) + "\n" + t.empty) + stale, 29_999);
    }
    if (name === "podcasts_episodes") {
      const rawShow = typeof args.show === "bigint" ? (args.show >= 1n && args.show <= 2_000_000_000_000n ? Number(args.show) : 0) : args.show;
      const show = podcastID(rawShow), result = await service.episodes(show, limit(args.limit), false, request.signal);
      const prefix = `${result.show.title}\n${result.show.publisher}\n${result.show.url}\n\n`;
      return clip(prefix + (result.episodes.length ? result.episodes.map(episodeLine).join("\n") : t.noEpisodes) + (result.stale ? `\n${errorText(result.stale, service.locale)} · ${fmt(t.readAt, { at: readTime(result.at, "Local", service.locale) })}` : ""), 29_999);
    }
    if (!store) throw new ReadError("storage");
    checkSignal(request.signal);
    const query = filterArg(args.query), genre = filterArg(args.genre), most = limit(args.limit, 50, 50);
    const list = await store.load();
    checkSignal(request.signal);
    const shows = list.shows.filter(show => { try { podcastID(show.id); return true; } catch { return false; } });
    if (!shows.length) return t.subEmpty;
    const matched = shows.filter(show => matchesShow(show, query, genre));
    if (!matched.length) return t.subNoMatches;
    const header = query || genre ? fmt(t.subMatched, { matched: matched.length, total: shows.length }) : fmt(t.subTotal, { total: shows.length });
    const shown = matched.slice(0, most);
    const lines = shown.map((show, index) => subscriptionLine(show, index));
    const footer = shown.length < matched.length ? fmt(t.subShowing, { shown: shown.length, matched: matched.length }) : "";
    return clip([header, lines.join("\n"), footer].filter(Boolean).join("\n"), 29_999);
  } catch (error) {
    checkSignal(signal);
    if (!(error instanceof ReadError) && request.signal.aborted && request.signal.reason instanceof ReadError) throw request.signal.reason;
    throw error;
  } finally { request.dispose(); }
}
export function connector(getService: () => Podcasts, getStore?: () => Storage): Handler { return withExactParams(async (method, params: unknown, call) => {
  const service = getService();
  if (params != null && (typeof params !== "object" || Array.isArray(params))) throw new ExtError(errorText(new ReadError("invalid"), service.locale), "invalid");
  const p = (params ?? {}) as Record<string, unknown>;
  if (p.contribution != null && typeof p.contribution !== "string") throw new ExtError(errorText(new ReadError("invalid"), service.locale), "invalid");
  if (p.contribution && p.contribution !== "podcasts") throw noContribution(String(p.contribution));
  if (method === "status") return service.status();
  if (method === "tools.list") return { tools: toolsFor(service.locale) };
  if (method === "tools.call") {
    if (typeof p.name !== "string") throw new ExtError(errorText(new ReadError("invalid"), service.locale), "invalid");
    try { return { text: await callTool(service, p.name, p.args, undefined, call?.params?.field("args"), getStore?.()) }; }
    catch (error) { if (error instanceof ReadError) throw new ExtError(errorText(error, service.locale), error.code === "invalid" ? "invalid" : undefined); throw error; }
  }
  throw unknownMethod("connector." + method);
}); }
