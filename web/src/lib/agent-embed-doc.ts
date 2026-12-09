// Builds the sandboxed `srcdoc` HTML document for Antigravity `<agent-embed>` widgets:
// - Strict `default-src 'none'` CSP (allowing only inline styles/scripts, data:/blob: images/fonts, and the local Tailwind asset when used)
// - Rewrites the exact gstatic Tailwind script reference to the locally hosted static asset
// - Maps Persona `--p-*` theme tokens to Antigravity semantic CSS variables, base typography, live theme updates (`themechange`), and ResizeObserver height reporting

import { BASE } from "./base";
import { sanitizeThemeValue, type ThemeSnapshot } from "./html-runtime/theme-tokens";

export const GSTATIC_TAILWIND_URL = "https://www.gstatic.com/antigravity/web/dev/tailwindcss.min.js";
export const LOCAL_TAILWIND_PATH = "/agent-embed/tailwindcss.min.js";

export const AGENT_EMBED_NARROW_BREAKPOINT_PX = 640;
export const AGENT_EMBED_MAX_HEIGHT_NARROW = 450;
export const AGENT_EMBED_MAX_HEIGHT_WIDE = 800;
export const AGENT_EMBED_MIN_HEIGHT = 48;

export const ANTIGRAVITY_THEME_VAR_NAMES = [
  "--background",
  "--content",
  "--card",
  "--sidebar",
  "--card-border",
  "--border",
  "--foreground",
  "--muted-foreground",
  "--placeholder",
  "--code-foreground",
  "--primary",
  "--primary-foreground",
  "--secondary",
  "--secondary-foreground",
  "--accent",
  "--link",
  "--success",
  "--warning",
  "--error",
  "--chart-1",
  "--chart-2",
  "--chart-3",
  "--chart-4",
  "--chart-5",
  "--chart-6",
] as const;

const SAFE_SCRIPT_URL_RE = /^https?:\/\/[^\s"'<>`;]+$/i;
const GSTATIC_SCRIPT_TAG_RE = /<script\b([^>]*?)\bsrc\s*=\s*(["'])https:\/\/www\.gstatic\.com\/antigravity\/web\/dev\/tailwindcss\.min\.js\2([^>]*)>/gi;

/** Resolves the absolute URL for the locally hosted Tailwind runtime, respecting reverse-proxy `BASE`. */
export function localTailwindURL(
  origin = typeof window !== "undefined" ? window.location.origin : "",
  base = BASE,
): string {
  const prefix = base ? base.replace(/\/+$/, "") : "";
  const path = `${prefix}${LOCAL_TAILWIND_PATH}`;
  return origin && origin !== "null" ? `${origin.replace(/\/+$/, "")}${path}` : path;
}

/**
 * Maps Persona's live `--p-*` theme snapshot onto Antigravity's semantic CSS variables
 * (plus the underlying `--p-*` variables for compatibility).
 */
export function mapPersonaToAntigravityThemeVars(snap: ThemeSnapshot): Record<string, string> {
  const dark = snap.dark;
  const pick = (key: keyof ThemeSnapshot["vars"], fallbackLight: string, fallbackDark: string): string => {
    const raw = snap.vars[key];
    const clean = raw ? sanitizeThemeValue(raw) : "";
    return clean || (dark ? fallbackDark : fallbackLight);
  };

  const background = pick("--p-page", "#f7f7f9", "#111113");
  const card = pick("--p-surface", "#ffffff", "#161618");
  const sidebar = pick("--p-canvas", "#f1f1f4", "#0b0b0c");
  const cardBorder = pick("--p-border", "rgba(0,0,0,0.09)", "rgba(255,255,255,0.10)");
  const border = pick("--p-border-strong", "rgba(0,0,0,0.16)", "rgba(255,255,255,0.16)");
  const foreground = pick("--p-ink", "#111113", "#f3f3f5");
  const mutedForeground = pick("--p-ink-2", "#52525b", "#a1a1aa");
  const placeholder = pick("--p-ink-3", "#71717a", "#71717a");
  const primary = pick("--p-accent", "#2563eb", "#3b82f6");
  const primaryForeground = pick("--p-accent-ink", "#ffffff", "#ffffff");
  const secondary = pick("--p-inset", "#ececf0", "#1e1e22");
  const accent = pick("--p-accent-tint", "rgba(37,99,235,0.10)", "rgba(59,130,246,0.16)");
  const success = pick("--p-green", "#16a34a", "#34d399");
  const warning = pick("--p-orange", "#d97706", "#fbbf24");
  const error = pick("--p-red", "#dc2626", "#f87171");
  const ai = pick("--p-ai", "#7c3aed", "#a78bfa");

  const mapped: Record<string, string> = {
    "--background": background,
    "--content": background,
    "--card": card,
    "--sidebar": sidebar,
    "--card-border": cardBorder,
    "--border": border,
    "--foreground": foreground,
    "--muted-foreground": mutedForeground,
    "--placeholder": placeholder,
    "--code-foreground": foreground,
    "--primary": primary,
    "--primary-foreground": primaryForeground,
    "--secondary": secondary,
    "--secondary-foreground": foreground,
    "--accent": accent,
    "--link": primary,
    "--success": success,
    "--warning": warning,
    "--error": error,
    "--chart-1": primary,
    "--chart-2": success,
    "--chart-3": warning,
    "--chart-4": ai,
    "--chart-5": error,
    "--chart-6": dark ? "#22d3ee" : "#0891b2",
  };

  for (const [k, raw] of Object.entries(snap.vars)) {
    if (!/^--p-[a-z0-9-]+$/.test(k)) continue;
    const clean = sanitizeThemeValue(String(raw ?? ""));
    if (clean) mapped[k] = clean;
  }

  return mapped;
}

/** Rewrites exact `<script src="https://www.gstatic.com/antigravity/web/dev/tailwindcss.min.js">` tags to the local URL. */
export function rewriteTailwindScriptTag(
  html: string,
  localUrl: string,
): { html: string; replaced: boolean } {
  let replaced = false;
  const safeUrl = SAFE_SCRIPT_URL_RE.test(localUrl) ? localUrl : "";
  if (!safeUrl) return { html, replaced: false };
  const next = html.replace(GSTATIC_SCRIPT_TAG_RE, (_match, before: string, quote: string, after: string) => {
    replaced = true;
    return `<script${before}src=${quote}${safeUrl}${quote}${after}>`;
  });
  return { html: next, replaced };
}

/** Builds the strict `default-src 'none'` CSP for `<agent-embed>` srcdoc frames. */
export function buildAgentEmbedCsp(allowedTailwindUrl?: string): string {
  const safeTailwind = allowedTailwindUrl && SAFE_SCRIPT_URL_RE.test(allowedTailwindUrl) ? allowedTailwindUrl : "";
  const scriptSrc = safeTailwind ? `script-src 'unsafe-inline' ${safeTailwind}` : "script-src 'unsafe-inline'";
  return [
    "default-src 'none'",
    scriptSrc,
    "style-src 'unsafe-inline'",
    "img-src data: blob:",
    "font-src data: blob:",
    "media-src 'none'",
    "connect-src 'none'",
    "frame-src 'none'",
    "child-src 'none'",
    "worker-src 'none'",
    "object-src 'none'",
    "manifest-src 'none'",
    "base-uri 'none'",
    "form-action 'none'",
  ].join("; ");
}

function escapeInlineJson(value: unknown): string {
  return JSON.stringify(value)
    .replace(/</g, "\\u003c")
    .replace(/>/g, "\\u003e")
    .replace(/&/g, "\\u0026")
    .replace(/\u2028/g, "\\u2028")
    .replace(/\u2029/g, "\\u2029");
}

function escapeAttr(value: string): string {
  return value.replace(/&/g, "&amp;").replace(/"/g, "&quot;").replace(/</g, "&lt;").replace(/>/g, "&gt;");
}

function buildThemeStyleBlock(dark: boolean, vars: Readonly<Record<string, string>>): string {
  const decls = [`color-scheme:${dark ? "dark" : "light"}`];
  for (const [k, v] of Object.entries(vars)) {
    if (!/^--[a-z0-9-]+$/.test(k)) continue;
    const clean = sanitizeThemeValue(v);
    if (clean) decls.push(`${k}:${clean}`);
  }
  return [
    `:root{${decls.join(";")}}`,
    `html,body{margin:0;padding:0;background:transparent;color:var(--foreground);font-family:var(--p-font-sans,ui-sans-serif,system-ui,-apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif);}`,
    `body{font-size:0.875rem;}`,
  ].join("\n");
}

function buildShimScript(nonce: string, dark: boolean): string {
  const cfg = escapeInlineJson({ nonce, dark });
  return `(function(){
"use strict";
var CFG=${cfg};
var D=document;
var R=D.documentElement;
function syncSchemeClass(isDark){
  R.style.colorScheme=isDark?"dark":"light";
  R.classList.toggle("dark",isDark);
  R.classList.toggle("light",!isDark);
}
syncSchemeClass(!!CFG.dark);
function applyTheme(isDark,vars){
  if(typeof isDark==="boolean")syncSchemeClass(isDark);
  if(vars&&typeof vars==="object"){
    var keys=Object.keys(vars);
    for(var i=0;i<keys.length;i++){
      var k=keys[i];
      if(/^--[a-z0-9-]+$/.test(k)){
        var v=String(vars[k]);
        if(v.length<=256&&!/[;{}<>\\\\]|url\\s*\\(|@import|expression\\s*\\(|javascript:/i.test(v)){
          R.style.setProperty(k,v);
        }
      }
    }
  }
  try{window.dispatchEvent(new Event("themechange"));}catch(e){}
}
window.addEventListener("message",function(e){
  var m=e.data;
  if(!m||m.__personaAgentEmbed!==true||m.nonce!==CFG.nonce)return;
  if(m.kind==="theme")applyTheme(m.dark,m.vars);
});
var lastH=-1;
var rafId=0;
function measure(){
  rafId=0;
  var b=D.body;
  if(!b)return;
  var rect=b.getBoundingClientRect();
  var h=Math.ceil(Math.max(b.scrollHeight||0,rect?rect.height:0));
  if(h>0&&h!==lastH){
    lastH=h;
    if(window.parent&&window.parent!==window){
      window.parent.postMessage({__personaAgentEmbed:true,nonce:CFG.nonce,kind:"resize",height:h},"*");
    }
  }
}
function schedule(){
  if(rafId)return;
  if(typeof requestAnimationFrame==="function")rafId=requestAnimationFrame(measure);
  else measure();
}
function watch(){
  schedule();
  if(typeof ResizeObserver==="function"){
    var ro=new ResizeObserver(schedule);
    if(D.body)ro.observe(D.body);
    ro.observe(R);
  }
  if(typeof MutationObserver==="function"&&D.body){
    var mo=new MutationObserver(schedule);
    mo.observe(D.body,{childList:true,subtree:true,attributes:true});
  }
}
if(D.readyState==="loading")D.addEventListener("DOMContentLoaded",watch,{once:true});
else watch();
window.addEventListener("load",schedule,{once:true});
})();`;
}

export interface AgentEmbedDocumentOptions {
  html: string;
  nonce: string;
  theme: ThemeSnapshot;
  localTailwindUrl?: string;
}

/**
 * Produces the final sandboxed `srcdoc` HTML with strict CSP, local Tailwind rewrite,
 * Antigravity semantic theme CSS variables, base typography, live `themechange` sync,
 * and ResizeObserver height reporting injected at the very top of `<head>`.
 */
export function buildAgentEmbedDocument({
  html,
  nonce,
  theme,
  localTailwindUrl = localTailwindURL(),
}: AgentEmbedDocumentOptions): { srcDoc: string; tailwindReplaced: boolean; csp: string } {
  const { html: rewrittenHtml, replaced } = rewriteTailwindScriptTag(html, localTailwindUrl);
  const csp = buildAgentEmbedCsp(replaced ? localTailwindUrl : undefined);
  const themeVars = mapPersonaToAntigravityThemeVars(theme);
  const headInjection = [
    `<meta http-equiv="Content-Security-Policy" content="${escapeAttr(csp)}">`,
    `<style data-persona-agent-embed-theme>${buildThemeStyleBlock(theme.dark, themeVars)}</style>`,
    `<script data-persona-agent-embed-shim>${buildShimScript(nonce, theme.dark)}</script>`,
  ].join("\n");

  const headOpen = /<head(?:\s[^>]*)?>/i.exec(rewrittenHtml);
  if (headOpen) {
    const insertAt = headOpen.index + headOpen[0].length;
    const srcDoc = `${rewrittenHtml.slice(0, insertAt)}\n${headInjection}\n${rewrittenHtml.slice(insertAt)}`;
    return { srcDoc, tailwindReplaced: replaced, csp };
  }

  const htmlOpen = /<html(?:\s[^>]*)?>/i.exec(rewrittenHtml);
  if (htmlOpen) {
    const insertAt = htmlOpen.index + htmlOpen[0].length;
    const srcDoc = `${rewrittenHtml.slice(0, insertAt)}\n<head>\n${headInjection}\n</head>\n${rewrittenHtml.slice(insertAt)}`;
    return { srcDoc, tailwindReplaced: replaced, csp };
  }

  const srcDoc = `<!DOCTYPE html>\n<html>\n<head>\n${headInjection}\n</head>\n<body>\n${rewrittenHtml}\n</body>\n</html>`;
  return { srcDoc, tailwindReplaced: replaced, csp };
}

/** Clamps reported embed height to the responsive viewport cap (<= 450px narrow, <= 800px wide). */
export function clampAgentEmbedHeight(measuredHeight: number, narrowViewport: boolean): number {
  const max = narrowViewport ? AGENT_EMBED_MAX_HEIGHT_NARROW : AGENT_EMBED_MAX_HEIGHT_WIDE;
  if (!Number.isFinite(measuredHeight) || measuredHeight <= 0) return AGENT_EMBED_MIN_HEIGHT;
  return Math.max(AGENT_EMBED_MIN_HEIGHT, Math.min(Math.ceil(measuredHeight), max));
}
