import { isMachineRef } from "../lib/files";
import { codePathRef, findPathRefs, splitAtRefs, type PathRef } from "../lib/path-refs";
import { optionValue, pathNames } from "./PathLinks";

// The little of hast this needs.
type HNode = { type: string; tagName?: string; value?: string; properties?: Record<string, unknown>; children?: HNode[] };

/**
 * A rehype plugin: text naming a path `linkable` says yes to becomes a link (href the path, data-line its line), and
 * so does a code span that is one. Links, code blocks and formulas are left alone.
 */
export function rehypePathLinks(linkable: (path: string) => boolean, file: (path: string) => boolean) {
  return () => (tree: HNode) => {
    const links: { path: string; text: HNode }[] = [];
    walk(tree, linkable, (ref, title, code, keepLabel) => {
      const child = code?.children?.[0] ?? { type: "text", value: title };
      if (!keepLabel && isMachineRef(ref.path) && file(ref.path)) links.push({ path: ref.path, text: child });
      return { type: "element", tagName: "a", properties: { href: ref.path, dataLine: ref.line, title, dataPathLink: true }, children: [code ?? child] };
    });
    const names = pathNames(links.map((link) => link.path));
    for (const { path, text } of links) {
      text.value = names.get(path) + text.value!.slice(path.length);
    }
  };
}

function walk(node: HNode, linkable: (path: string) => boolean, anchor: (ref: PathRef, title: string, code?: HNode, keepLabel?: boolean) => HNode) {
  if (!node.children) return;
  const out: HNode[] = [];
  for (const [i, c] of node.children.entries()) {
    if (c.type === "text" && c.value) {
      const parts = splitAtRefs(c.value, findPathRefs(c.value), linkable);
      if (parts.length === 1) out.push(c);
      else for (const p of parts) if (typeof p === "string") p && out.push({ type: "text", value: p });
      else out.push(anchor(p, c.value.slice(p.start, p.end), undefined, optionValue(c.value.slice(0, p.start))));
      continue;
    }
    if (c.type !== "element" || c.tagName === "a" || c.tagName === "pre" || isMath(c)) {
      out.push(c);
      continue;
    }
    if (c.tagName === "code") {
      const text = c.children?.[0]?.value ?? "";
      const ref = codePathRef(text);
      if (!ref || !linkable(ref.path)) {
        out.push(c);
        continue;
      }
      // Parentheses and surrounding space belong to the sentence, outside the code link.
      const { start, end } = ref;
      if (start) out.push({ type: "text", value: text.slice(0, start) });
      const label = text.slice(start, end);
      const code = { ...c, children: [{ type: "text", value: label }] };
      out.push(anchor(ref, label, code, optionValue(node.children[i - 1]?.value ?? "")));
      if (end < text.length) out.push({ type: "text", value: text.slice(end) });
      continue;
    }
    walk(c, linkable, anchor);
    out.push(c);
  }
  node.children = out;
}

function isMath(n: HNode) {
  const cls = n.properties?.className;
  return Array.isArray(cls) && cls.some((c) => typeof c === "string" && /katex|math/.test(c));
}
