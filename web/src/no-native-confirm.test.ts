/// <reference types="node" />
// Keep the browser's own dialogs out of the web app: confirm() (#18014), and prompt() / alert() (#23646), which a
// page answers with askConfirm, a Menu row's own input (MenuItem.rename) or a Dialog. Locally scoped functions and
// callbacks are allowed. The prompts still left are listed in LEFT, which only shrinks.
import { readFileSync } from "node:fs";
import { relative } from "node:path";
import { fileURLToPath } from "node:url";
import ts from "typescript";
import { describe, expect, it } from "vitest";

const root = fileURLToPath(new URL(".", import.meta.url));
const globals = new Set(["window", "globalThis", "self"]);
const DIALOGS = new Set(["confirm", "prompt", "alert"]);
/** Browser dialogs still in a file (a usage account's alias), by file and call: each goes when its place moves. */
const LEFT: Record<string, string[]> = { "views/UsagePopover.tsx": ["prompt", "prompt"] };

function unwrap(expression: ts.Expression): ts.Expression {
  return ts.isParenthesizedExpression(expression) ? unwrap(expression.expression) : expression;
}

function nativeConfirms(files: string[], host?: ts.CompilerHost): string[] {
  // With the DOM library omitted, an unbound identifier is precisely the bare browser call we want to catch.
  const program = ts.createProgram(files, { noLib: true, noResolve: true, allowJs: true, jsx: ts.JsxEmit.Preserve }, host);
  const checker = program.getTypeChecker();
  const offenders: string[] = [];
  for (const file of program.getSourceFiles()) {
    function visit(node: ts.Node) {
      const name = ts.isPropertyAccessExpression(node) ? node.name.text
        : ts.isElementAccessExpression(node) && ts.isStringLiteralLike(node.argumentExpression) ? node.argumentExpression.text : undefined;
      const receiver = ts.isPropertyAccessExpression(node) || ts.isElementAccessExpression(node)
        ? unwrap(node.expression) : undefined;
      const called = ts.isCallExpression(node) ? unwrap(node.expression) : undefined;
      const member = name !== undefined && DIALOGS.has(name) && receiver && ts.isIdentifier(receiver) && globals.has(receiver.text);
      const bare = called && ts.isIdentifier(called) && DIALOGS.has(called.text) && !checker.getSymbolAtLocation(called);
      if (member || bare) {
        const { line } = file.getLineAndCharacterOfPosition(node.getStart(file));
        offenders.push(`${relative(root, file.fileName)}:${line + 1} ${member ? name : (called as ts.Identifier).text}`);
      }
      ts.forEachChild(node, visit);
    }
    visit(file);
  }
  return offenders;
}

/** The offenders by file, each file's calls in order ("views/x.tsx" → ["prompt", …]). */
function byFile(offenders: string[]): Record<string, string[]> {
  const out: Record<string, string[]> = {};
  for (const o of offenders) {
    const [at, call] = o.split(" ");
    (out[at.replace(/:\d+$/, "")] ??= []).push(call);
  }
  return out;
}

describe("no browser-native dialog under web/src", () => {
  const files = ts.sys.readDirectory(root, [".ts", ".tsx", ".js", ".jsx", ".mjs"], ["**/*.test.*", "**/*.spec.*", "**/*.d.ts"]);
  const found = byFile(nativeConfirms(files.filter((file) => /\b(confirm|prompt|alert)\b/.test(readFileSync(file, "utf8")))));

  it("finds no browser-native confirm, prompt or alert beyond the ones left", () => {
    expect(found).toEqual(LEFT);
  });

  it("finds a bare call even when another scope binds the same name", () => {
    const file = `${root}example.ts`;
    const host = ts.createCompilerHost({});
    host.getSourceFile = (name, version) => name === file ? ts.createSourceFile(name, [
      "{ const confirm = () => true; confirm(); }",
      "confirm('bare');",
      "window?.['confirm']('qualified');",
      "const show = () => `message ${confirm('interpolated')}`;",
    ].join("\n"), version) : undefined;
    expect(nativeConfirms([file], host)).toEqual(["example.ts:2 confirm", "example.ts:3 confirm", "example.ts:4 confirm"]);
  });

  it("finds prompt and alert the same way", () => {
    const file = `${root}example.ts`;
    const host = ts.createCompilerHost({});
    host.getSourceFile = (name, version) => name === file ? ts.createSourceFile(name, [
      "{ const prompt = () => ''; prompt(); }",
      "prompt('bare');",
      "window.alert('qualified');",
      "const words = { prompt: 'a field' }; words.prompt;",
    ].join("\n"), version) : undefined;
    expect(nativeConfirms([file], host)).toEqual(["example.ts:2 prompt", "example.ts:3 alert"]);
  });
});
