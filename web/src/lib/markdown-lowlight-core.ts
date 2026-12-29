// Core syntax-highlighting grammars for the lazy Markdown worker: the everyday languages most chat code blocks use,
// loaded on worker warmup or first code block. Less common `lowlight` common grammars load on demand from
// `lib/markdown-lowlight-extra.ts` only when a block requests one.
import { createLowlight } from "lowlight";
import bash from "highlight.js/lib/languages/bash";
import css from "highlight.js/lib/languages/css";
import diff from "highlight.js/lib/languages/diff";
import go from "highlight.js/lib/languages/go";
import javascript from "highlight.js/lib/languages/javascript";
import json from "highlight.js/lib/languages/json";
import markdown from "highlight.js/lib/languages/markdown";
import plaintext from "highlight.js/lib/languages/plaintext";
import python from "highlight.js/lib/languages/python";
import shell from "highlight.js/lib/languages/shell";
import sql from "highlight.js/lib/languages/sql";
import typescript from "highlight.js/lib/languages/typescript";
import xml from "highlight.js/lib/languages/xml";
import yaml from "highlight.js/lib/languages/yaml";

export const coreGrammars = {
  bash,
  css,
  diff,
  go,
  javascript,
  json,
  markdown,
  plaintext,
  python,
  shell,
  sql,
  typescript,
  xml,
  yaml,
};

export type WorkerLowlight = ReturnType<typeof createLowlight>;

/** Creates the worker's lowlight instance with the core everyday grammars registered. */
export function createCoreLowlight(): WorkerLowlight {
  return createLowlight(coreGrammars);
}
