// Executable U6 Core UI governance checks over spec/ui-governance/ (docs/review/ux-invariants.md U6,
// docs/architecture/core-ui-governance.md). Reads the checked-in manifests and the Web production sources directly,
// without a browser or a build artifact, and fails closed when a Web binding, placement classification or exemption
// no longer matches the files on disk.
import { existsSync, readFileSync, readdirSync, statSync } from "node:fs";
import { join, posix, relative, sep } from "node:path";
import { fileURLToPath } from "node:url";
import ts from "typescript";
import { describe, expect, it } from "vitest";
import { WEB_UI_PLACEMENT_REGISTRY } from "../src/lib/ui-placements-registry";

const REPO = fileURLToPath(new URL("../../", import.meta.url));
const SLOTS_PATH = "spec/ui-governance/slots.json";
const PAGES_PATH = "spec/ui-governance/page-exemptions.json";
const GATES_PATH = "spec/ui-governance/parent-gates.json";
const BUDGETS_PATH = "spec/ui-governance/region-budgets.json";

interface WebSlot {
  client: string;
  surface: string;
  adapter: string;
  binding: Record<string, unknown>;
}

interface SlotsManifest {
  slots: WebSlot[];
  migrations?: { from: string; to: string }[];
  retirements?: unknown[];
}

interface PageExemptions {
  pages: { client: string; path: string; rationale: string }[];
  page_roots: { client: string; root: string; rationale: string; exclude?: string[] }[];
}

interface RegionBudgetRow {
  region: string;
  tier: string;
  pinned_budget: Record<string, number>;
}

interface ParentGateRow {
  region: string;
  entry?: string;
  parent_gate: string | { kind: string; id: string };
}

const slots = JSON.parse(readFileSync(new URL("../../spec/ui-governance/slots.json", import.meta.url), "utf8")) as SlotsManifest;
const pageExemptions = JSON.parse(readFileSync(new URL("../../spec/ui-governance/page-exemptions.json", import.meta.url), "utf8")) as PageExemptions;
const parentGates = JSON.parse(readFileSync(new URL("../../spec/ui-governance/parent-gates.json", import.meta.url), "utf8")) as { gates: ParentGateRow[] };
const regionBudgets = JSON.parse(readFileSync(new URL("../../spec/ui-governance/region-budgets.json", import.meta.url), "utf8")) as { regions: RegionBudgetRow[] };

const ID_PATTERN = /^(?:core\/[^/]+|module\/[^/]+\/[^/]+)$/;
const WEB_SLOT_ROLES = new Set(["containers", "builders", "bindings"]);
const WEB_SLOT_SURFACES = new Set([
  "card-actions", "composer", "composer-essential", "context-menu", "conversation-banners", "conversation-header",
  "conversation-row", "conversation-tools", "link-routing", "message-actions", "message-body", "message-display-mode", "message-stream",
  "model-picker", "module-contributions", "navigation", "navigation-links", "page-toolbar", "root-overlays",
  "row-actions", "workspace-toolbar", "core/navigation.extension-conversation",
]);

// #40706 retired the stopped-line surface; scripts/ci/ui_governance/web_ast.mjs (`retiredEssential`) leaves these
// composer-essential names out of the vocabulary. Every other web slot binding symbol must resolve to a declaration.
const RETIRED_WEB_SLOT_SYMBOLS: Record<string, ReadonlySet<string>> = {
  "web/src/views/shell/chat/ChatView.tsx": new Set(["stoppedLine", "StoppedAgentLine"]),
  "web/src/views/shell/chat/ReadOnlyAgentLine.tsx": new Set(["canResume", "resumeAgent"]),
};

// Region pinned-budget rows split into regions declared by the Web placement registry and server-only regions that
// have no Web registry entry. Pinning both sets keeps deleting or renaming a budget row from escaping.
const REGISTRY_BUDGET_REGIONS = [
  "core/agents.directory-actions", "core/agents.history-actions", "core/agents.launch-bar",
  "core/agents.row-menu", "core/agents.workspace-board-toolbar", "core/agents.worktree-actions",
  "core/composer.actions", "core/composer.attachments-menu", "core/composer.draft-tools",
  "core/composer.input-and-delivery", "core/composer.status-bar", "core/composer.trailing-actions",
  "core/conversation.activity-status", "core/conversation.background-drawer", "core/conversation.checkpoint-fork",
  "core/conversation.chrome", "core/conversation.header", "core/conversation.header-actions",
  "core/conversation.header-overflow", "core/conversation.interactive-cards", "core/conversation.nav-rail-bucket", "core/conversation.task-tray",
  "core/devices.actions", "core/devices.screen-sharing-session", "core/devices.status",
  "core/files.browser-toolbar", "core/files.preview-toolbar", "core/files.workspace-tabs",
  "core/inbox.detail-toolbar", "core/inbox.list-toolbar", "core/inbox.reply-delivery",
  "core/media.health-starter", "core/media.live-call-and-recording", "core/media.online-meetings",
  "core/message.footer", "core/message.more", "core/message.process-blocks",
  "core/message.selection-toolbar", "core/messages.workspace-toolbar", "core/model.agy-accounts",
  "core/navigation.assistant-switcher", "core/navigation.mobile-tab-bar", "core/navigation.page-pin", "core/navigation.sidebar-agents",
  "core/navigation.sidebar-conversation-menu", "core/navigation.sidebar-conversations", "core/navigation.sidebar-footer",
  "core/navigation.sidebar-header", "core/navigation.sidebar-hover-card", "core/overview.arrangement-editor",
  "core/overview.header", "core/projects.spaces-actions", "core/reviews.live-call",
  "core/schedules.attention", "core/schedules.automation-toolbar", "core/settings.appearance-editor",
  "core/settings.directory", "core/settings.meeting-auto-join", "core/settings.navigation-editor",
  "core/shell.navigation-and-connection", "core/shell.side-workspace", "core/tasks.board-toolbar",
  "core/tasks.detail-toolbar", "core/tasks.direction-okr", "core/terminal.active-pane",
  "core/terminal.history-and-pane-actions", "core/usage.popover", "core/web-and-document-preview.toolbar",
];
const SERVER_ONLY_BUDGET_REGIONS = [
  "core/conversation.delivery-actions",
  "core/navigation.sidebar",
  "core/published.card-actions",
  "core/todos.calendar-options",
];

const source = (path: string): string => readFileSync(join(REPO, path), "utf8");
const isProductionWebSource = (path: string): boolean =>
  /\.(?:tsx?|jsx?)$/.test(path) && !/(?:^|\/)(?:__tests__|tests?|testdata|fixtures|node_modules|build|e2e)\//.test(path)
  && !/\.(?:test|spec)\.[^.]+$/.test(path);

function walk(dir: string, extensions: RegExp): string[] {
  const out: string[] = [];
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const full = join(dir, entry.name);
    if (entry.isDirectory()) out.push(...walk(full, extensions));
    else if (extensions.test(entry.name)) out.push(full);
  }
  return out;
}

function repoPath(abs: string): string {
  return relative(REPO, abs).split(sep).join("/");
}

interface SourceFacts {
  declarations: Set<string>;
  localDeclarations: Set<string>;
  declarationScopes: Map<string, Set<string>>;
  exportedDeclarations: Set<string>;
  imports: Map<string, { specifier: string; importedName: string }>;
  reexports: Map<string, { specifier: string; importedName: string }>;
  modules: string[];
  stringArrays: Map<string, Set<string>>;
  defaultExport: boolean;
}

const sourceFactsCache = new Map<string, SourceFacts>();

function unwrapExpression(node: ts.Expression): ts.Expression {
  let current = node;
  while (ts.isAsExpression(current) || ts.isParenthesizedExpression(current) || ts.isNonNullExpression(current)) {
    current = current.expression;
  }
  return current;
}

/**
 * Parses one production source with the TypeScript AST. `declarations` holds only real value/type declarations and
 * bindings (plus import/export specifiers); object properties, shorthand properties and JSX attribute names are not
 * declarations and can never satisfy a binding symbol. Comments and substring lookalikes cannot satisfy one either.
 */
function sourceFacts(path: string): SourceFacts {
  const cached = sourceFactsCache.get(path);
  if (cached) return cached;
  const text = source(path);
  const file = ts.createSourceFile(path, text, ts.ScriptTarget.Latest, true, path.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS);
  const declarations = new Set<string>();
  const localDeclarations = new Set<string>();
  const declarationScopes = new Map<string, Set<string>>();
  const exportedDeclarations = new Set<string>();
  const imports = new Map<string, { specifier: string; importedName: string }>();
  const reexports = new Map<string, { specifier: string; importedName: string }>();
  const modules = new Set<string>();
  const stringArrays = new Map<string, Set<string>>();
  let defaultExport = false;
  const addScope = (name: string, scope: string) => {
    if (!declarationScopes.has(name)) declarationScopes.set(name, new Set());
    declarationScopes.get(name)!.add(scope);
  };
  const declare = (name: string | undefined, scope: string) => {
    if (!name) return;
    declarations.add(name);
    localDeclarations.add(name);
    addScope(name, scope);
  };
  const declareImport = (name: string | undefined) => {
    if (!name) return;
    declarations.add(name);
    addScope(name, "(top)");
  };
  const declareExport = (name: string | undefined) => {
    if (!name) return;
    declarations.add(name);
    exportedDeclarations.add(name);
    addScope(name, "(top)");
  };
  const exportDeclared = (name: string | undefined) => {
    if (name) exportedDeclarations.add(name);
  };
  const hasModifier = (node: ts.Node, kind: ts.SyntaxKind) =>
    (node as { modifiers?: readonly ts.ModifierLike[] }).modifiers?.some((modifier) => modifier.kind === kind) ?? false;
  const isFunctionLike = (node: ts.Node): boolean =>
    ts.isFunctionDeclaration(node) || ts.isFunctionExpression(node) || ts.isArrowFunction(node)
    || ts.isMethodDeclaration(node) || ts.isConstructorDeclaration(node)
    || ts.isGetAccessorDeclaration(node) || ts.isSetAccessorDeclaration(node);
  const functionScopeName = (node: ts.Node): string => {
    const named = (node as { name?: ts.Node }).name;
    if (named && ts.isIdentifier(named)) return named.text;
    const parent = node.parent;
    if (parent && ts.isVariableDeclaration(parent) && ts.isIdentifier(parent.name)) return parent.name.text;
    if (parent && ts.isPropertyAssignment(parent) && ts.isIdentifier(parent.name)) return parent.name.text;
    return `(anonymous@${file.getLineAndCharacterOfPosition(node.getStart(file)).line})`;
  };
  const visit = (node: ts.Node, rootScope: string | null): void => {
    const scope = rootScope ?? "(top)";
    if (isFunctionLike(node)) {
      const nextScope = rootScope ?? functionScopeName(node);
      if (ts.isFunctionDeclaration(node) && node.name) {
        declare(node.name.text, scope);
        if (hasModifier(node, ts.SyntaxKind.DefaultKeyword)) defaultExport = true;
        else if (hasModifier(node, ts.SyntaxKind.ExportKeyword)) exportDeclared(node.name.text);
      }
      for (const parameter of node.parameters ?? []) visit(parameter, nextScope);
      if (node.body) visit(node.body, nextScope);
      return;
    }
    if (ts.isClassDeclaration(node)) {
      declare(node.name?.text, scope);
      if (hasModifier(node, ts.SyntaxKind.DefaultKeyword)) defaultExport = true;
      else if (hasModifier(node, ts.SyntaxKind.ExportKeyword)) exportDeclared(node.name?.text);
    } else if (ts.isVariableDeclaration(node) && ts.isIdentifier(node.name)) {
      declare(node.name.text, scope);
      const list = node.parent;
      const statement = list && ts.isVariableDeclarationList(list) ? list.parent : undefined;
      if (statement && ts.isVariableStatement(statement) && hasModifier(statement, ts.SyntaxKind.ExportKeyword)) {
        exportDeclared(node.name.text);
      }
    } else if (ts.isEnumDeclaration(node) || ts.isTypeAliasDeclaration(node) || ts.isInterfaceDeclaration(node)) {
      declare(node.name.text, scope);
      if (hasModifier(node, ts.SyntaxKind.ExportKeyword)) exportDeclared(node.name.text);
    } else if (ts.isParameter(node) && ts.isIdentifier(node.name)) {
      declare(node.name.text, scope);
    } else if (ts.isBindingElement(node) && ts.isIdentifier(node.name)) {
      declare(node.name.text, scope);
    } else if (ts.isImportSpecifier(node)) {
      declareImport(node.name.text);
    } else if (ts.isImportClause(node) && node.name) {
      declareImport(node.name.text);
    } else if (ts.isNamespaceImport(node)) {
      declareImport(node.name.text);
    } else if (ts.isExportSpecifier(node)) {
      declareExport(node.name.text);
      if (node.propertyName) declarations.add(node.propertyName.text);
      if (node.name.text === "default") defaultExport = true;
    }
    if (ts.isImportDeclaration(node) && node.moduleSpecifier && ts.isStringLiteral(node.moduleSpecifier)) {
      const specifier = node.moduleSpecifier.text;
      modules.add(specifier);
      const clause = node.importClause;
      if (clause) {
        if (clause.name) imports.set(clause.name.text, { specifier, importedName: "default" });
        if (clause.namedBindings) {
          if (ts.isNamespaceImport(clause.namedBindings)) {
            imports.set(clause.namedBindings.name.text, { specifier, importedName: "*" });
          } else {
            for (const element of clause.namedBindings.elements) {
              imports.set(element.name.text, {
                specifier,
                importedName: element.propertyName ? element.propertyName.text : element.name.text,
              });
            }
          }
        }
      }
    }
    if (ts.isExportDeclaration(node) && node.moduleSpecifier && ts.isStringLiteral(node.moduleSpecifier)) {
      const specifier = node.moduleSpecifier.text;
      modules.add(specifier);
      if (node.namedBindings && ts.isNamedExports(node.namedBindings)) {
        for (const element of node.namedBindings.elements) {
          const exportedName = element.name.text;
          const importedName = element.propertyName ? element.propertyName.text : element.name.text;
          if (exportedName === "default") defaultExport = true;
          else reexports.set(exportedName, { specifier, importedName });
        }
      }
    }
    if (ts.isCallExpression(node) && node.expression.kind === ts.SyntaxKind.ImportKeyword && node.arguments[0] && ts.isStringLiteral(node.arguments[0])) {
      modules.add(node.arguments[0].text);
    }
    if (ts.isExportAssignment(node)) defaultExport = true;
    if (ts.isPropertyAssignment(node)) {
      const key = ts.isIdentifier(node.name) ? node.name.text : ts.isStringLiteral(node.name) ? node.name.text : undefined;
      const initializer = unwrapExpression(node.initializer);
      if (key && ts.isArrayLiteralExpression(initializer)) {
        const values = initializer.elements.filter(ts.isStringLiteral).map((element) => element.text);
        if (values.length > 0) {
          if (!stringArrays.has(key)) stringArrays.set(key, new Set());
          for (const value of values) stringArrays.get(key)!.add(value);
        }
      }
    }
    ts.forEachChild(node, (child) => visit(child, rootScope));
  };
  visit(file, null);
  const facts: SourceFacts = {
    declarations,
    localDeclarations,
    declarationScopes,
    exportedDeclarations,
    imports,
    reexports,
    modules: [...modules],
    stringArrays,
    defaultExport,
  };
  sourceFactsCache.set(path, facts);
  return facts;
}

function resolveModule(fromPath: string, specifier: string): string | null {
  if (!specifier.startsWith(".")) return null;
  const base = posix.normalize(posix.join(posix.dirname(fromPath), specifier));
  const candidates = [base, `${base}.ts`, `${base}.tsx`, `${base}.js`, `${base}.jsx`, `${base}/index.ts`, `${base}/index.tsx`];
  for (const candidate of candidates) {
    const absolute = join(REPO, candidate);
    if (existsSync(absolute) && statSync(absolute).isFile()) return candidate;
  }
  return null;
}

/** Whether `symbol` resolves to a real declaration in `path` or an exported source reached through a relative import. */
function declaresSymbol(path: string, symbol: string, seen = new Set<string>()): boolean {
  if (seen.has(path)) return false;
  seen.add(path);
  const facts = sourceFacts(path);
  if (facts.localDeclarations.has(symbol)) return true;
  const imported = facts.imports.get(symbol) ?? facts.reexports.get(symbol);
  if (!imported) return false;
  const target = resolveModule(path, imported.specifier);
  if (!target) return false;
  const targetFacts = sourceFacts(target);
  if (imported.importedName === "*") return true;
  if (imported.importedName === "default") return targetFacts.defaultExport;
  return targetFacts.exportedDeclarations.has(imported.importedName);
}

/**
 * Searches a bounded relative-import closure for an exported declaration only. Used for host bindings that reach a
 * page or shell component through a lazy import (root overlays and the conversation header's ShellHeaderSlots); an
 * unrelated same-named property or JSX attribute in a reachable file cannot satisfy it.
 */
function reachableDeclares(files: string[], symbol: string, maxDepth = 3): boolean {
  const seen = new Set(files);
  let frontier = [...files];
  for (let depth = 0; depth <= maxDepth; depth++) {
    for (const file of frontier) if (sourceFacts(file).exportedDeclarations.has(symbol)) return true;
    if (depth === maxDepth) break;
    const next: string[] = [];
    for (const file of frontier) {
      for (const specifier of sourceFacts(file).modules) {
        const target = resolveModule(file, specifier);
        if (target && target.startsWith("web/src/") && !seen.has(target)) {
          seen.add(target);
          next.push(target);
        }
      }
    }
    frontier = next;
  }
  return false;
}

/** Static `data-ui-placement` IDs from double/single quoted attributes and JSX string/template expressions. */
function staticPlacementIDs(text: string): string[] {
  const pattern = /data-ui-placement=(?:"([^"]+)"|'([^']+)'|\{\s*(?:"([^"]+)"|'([^']+)'|`([^`$]+)`)\s*\})/g;
  const ids: string[] = [];
  for (const match of text.matchAll(pattern)) {
    const id = match[1] ?? match[2] ?? match[3] ?? match[4] ?? match[5] ?? "";
    if (/^(?:core|module|protected)\//.test(id)) ids.push(id);
  }
  return ids;
}

/** Every production Web path named by a slots.json binding (the header graph, direct host maps and their children). */
function webSlotHostPaths(): Set<string> {
  const paths = new Set<string>();
  const add = (value: unknown) => {
    if (typeof value === "string" && value.startsWith("web/")) paths.add(value);
  };
  for (const slot of slots.slots) {
    if (slot.client !== "web") continue;
    const binding = slot.binding as Record<string, any>;
    if ("container" in binding) {
      add(binding.container?.path);
      for (const path of Object.keys(binding.container?.shellHeaders ?? {})) add(path);
      for (const path of Object.keys(binding.builders?.arrays ?? {})) add(path);
      for (const path of binding.builders?.callers ?? []) add(path);
      add(binding.bindings?.placements);
      for (const path of binding.bindings?.children ?? []) add(path);
      for (const path of Object.keys(binding.bindings?.renderers ?? {})) add(path);
    } else {
      for (const path of Object.keys(binding)) add(path);
    }
  }
  return paths;
}

/** The protected shell, conversation and launcher names that page exemptions never cover (pages.py). */
const PROTECTED = /chat|conversation|message|timeline|composer|sidebar|navigation|navigator|tabbar|router|shell|root|^nav|^appbar|^mainactivity|^settings(home|categor|entries)/;
function protectedSource(path: string): boolean {
  const parts = path.split("/");
  const stem = (parts.at(-1) ?? "").replace(/\.[^.]+$/, "").toLowerCase();
  if (stem === "app" || stem === "main" || stem === "index") return true;
  return parts.some((part) => PROTECTED.test(part.toLowerCase().replace(/[-_.]/g, "")));
}

function expectNonEmptyString(value: unknown, label: string): void {
  expect(typeof value, `${label} is a string`).toBe("string");
  expect((value as string).trim().length, `${label} is non-empty`).toBeGreaterThan(0);
}

describe("U6 spec/ui-governance manifests", () => {
  it("slots.json web bindings classify every surface and resolve every binding symbol in production source", () => {
    expect(Array.isArray(slots.slots)).toBe(true);
    expect(slots.slots.length).toBeGreaterThan(0);
    expect(Object.keys(slots).sort()).toEqual(["migrations", "retirements", "slots"]);

    const managed = new Set<string>();
    const hosts = new Set<string>();
    const webSurfaces = new Set<string>();
    const missingSymbols: string[] = [];
    let webSlots = 0;
    let containerSlots = 0;
    let validatedSymbols = 0;
    let retiredSymbols = 0;

    for (const slot of slots.slots) {
      expect(Object.keys(slot).sort(), "slot record fields").toEqual(["adapter", "binding", "client", "surface"]);
      expectNonEmptyString(slot.client, "slot client");
      expectNonEmptyString(slot.surface, "slot surface");
      expectNonEmptyString(slot.adapter, "slot adapter");
      expect(slot.binding && typeof slot.binding === "object" && !Array.isArray(slot.binding), `${slot.client}/${slot.surface} binding object`).toBe(true);
      expect(Object.keys(slot.binding).length, `${slot.client}/${slot.surface} binding entries`).toBeGreaterThan(0);
      if (slot.client !== "web") continue;
      webSlots++;
      webSurfaces.add(slot.surface);
      expect(slot.adapter, `${slot.surface} adapter`).toBe("react");
      expect(WEB_SLOT_SURFACES.has(slot.surface), `classified web surface ${slot.surface}`).toBe(true);

      const binding = slot.binding as Record<string, any>;
      const slotItems: { path: string; role: string; symbol: string }[] = [];
      if ("container" in binding) {
        containerSlots++;
        expect(slot.surface).toBe("conversation-header");
        expect(Object.keys(binding).sort()).toEqual(["bindings", "builders", "container"]);
        const container = binding.container;
        expectNonEmptyString(container.path, "container.path");
        expectNonEmptyString(container.component, "container.component");
        expectNonEmptyString(container.element, "container.element");
        expect(container.path.startsWith("web/"), `${container.path} under web/`).toBe(true);
        hosts.add(container.path);
        for (const [path, symbol] of Object.entries(container.shellHeaders ?? {})) {
          expect(String(path).startsWith("web/"), `${path} under web/`).toBe(true);
          expectNonEmptyString(symbol, `shellHeaders ${path}`);
          hosts.add(String(path));
          slotItems.push({ path: String(path), role: "shellHeaders", symbol: String(symbol) });
        }
        slotItems.push({ path: container.path, role: "component", symbol: container.component });
        const builders = binding.builders;
        expect(builders && typeof builders === "object").toBe(true);
        expectNonEmptyString(builders.offers, "header offers builder");
        expect(Array.isArray(builders.menu) && builders.menu.length > 0, "header menu builders").toBe(true);
        slotItems.push({ path: container.path, role: "builders.offers", symbol: builders.offers });
        for (const symbol of builders.menu) slotItems.push({ path: container.path, role: "builders.menu", symbol: String(symbol) });
        for (const [path, symbols] of Object.entries(builders.arrays ?? {})) {
          expect(path.startsWith("web/"), `${path} under web/`).toBe(true);
          hosts.add(path);
          for (const symbol of Object.keys(symbols as Record<string, unknown>)) {
            slotItems.push({ path, role: "builders.arrays", symbol });
          }
        }
        for (const path of builders.callers ?? []) {
          expect(String(path).startsWith("web/"), `${path} under web/`).toBe(true);
          hosts.add(String(path));
        }
        const bindings = binding.bindings;
        expectNonEmptyString(bindings.placements, "header placements binding");
        expect(bindings.placements.startsWith("web/"), `${bindings.placements} under web/`).toBe(true);
        hosts.add(bindings.placements);
        for (const key of ["toolbar", "shell", "menu"]) {
          expectNonEmptyString(bindings[key], `header ${key} binding`);
          slotItems.push({ path: container.path, role: `bindings.${key}`, symbol: String(bindings[key]) });
        }
        for (const path of bindings.children ?? []) {
          expect(String(path).startsWith("web/"), `${path} under web/`).toBe(true);
          hosts.add(String(path));
        }
        for (const [path, symbols] of Object.entries(bindings.renderers ?? {})) {
          expect(path.startsWith("web/"), `${path} under web/`).toBe(true);
          hosts.add(path);
          for (const symbol of symbols as string[]) slotItems.push({ path, role: "bindings.renderers", symbol });
        }
      } else {
        for (const [path, roles] of Object.entries(binding)) {
          expect(path.startsWith("web/"), `${slot.surface} host ${path} under web/`).toBe(true);
          hosts.add(path);
          expect(roles && typeof roles === "object" && !Array.isArray(roles), `${path} roles object`).toBe(true);
          expect(Object.keys(roles as Record<string, unknown>).length, `${path} roles`).toBeGreaterThan(0);
          for (const [role, names] of Object.entries(roles as Record<string, string[]>)) {
            expect(WEB_SLOT_ROLES.has(role), `${slot.surface}/${path} role ${role}`).toBe(true);
            expect(Array.isArray(names) && names.length > 0, `${path} ${role} symbols`).toBe(true);
            for (const name of names) {
              expectNonEmptyString(name, `${path} ${role} symbol`);
              const key = `${slot.surface}|${path}|${role}|${name}`;
              expect(managed.has(key), `duplicate managed slot ${key}`).toBe(false);
              managed.add(key);
              slotItems.push({ path, role, symbol: name });
            }
          }
        }
      }

      const slotSymbolsByPath = new Map<string, Set<string>>();
      for (const item of slotItems) {
        if (RETIRED_WEB_SLOT_SYMBOLS[item.path]?.has(item.symbol)) continue;
        if (item.symbol.includes("#")) continue;
        if (slot.surface === "module-contributions" && item.symbol.includes(":")) continue;
        if (!slotSymbolsByPath.has(item.path)) slotSymbolsByPath.set(item.path, new Set());
        slotSymbolsByPath.get(item.path)!.add(item.symbol);
      }
      const dominantScopes = new Map<string, string>();
      for (const [path, symbols] of slotSymbolsByPath) {
        const facts = sourceFacts(path);
        const counts = new Map<string, number>();
        for (const symbol of symbols) {
          for (const scope of facts.declarationScopes.get(symbol) ?? []) {
            if (scope !== "(top)") counts.set(scope, (counts.get(scope) ?? 0) + 1);
          }
        }
        const best = [...counts.entries()].sort((a, b) => b[1] - a[1])[0];
        if (best) dominantScopes.set(path, best[0]);
      }
      for (const item of slotItems) {
        if (RETIRED_WEB_SLOT_SYMBOLS[item.path]?.has(item.symbol)) {
          retiredSymbols++;
          continue;
        }
        validatedSymbols++;
        let declared = false;
        if (item.symbol.includes("#")) {
          const hash = item.symbol.indexOf("#");
          const target = resolveModule(item.path, item.symbol.slice(0, hash));
          declared = Boolean(target && declaresSymbol(target, item.symbol.slice(hash + 1)));
        } else if (slot.surface === "module-contributions" && item.symbol.includes(":")) {
          const colon = item.symbol.indexOf(":");
          const values = sourceFacts(item.path).stringArrays.get(item.symbol.slice(0, colon));
          declared = Boolean(values?.has(item.symbol.slice(colon + 1)));
        } else {
          const facts = sourceFacts(item.path);
          if (facts.localDeclarations.has(item.symbol)) {
            const scopes = facts.declarationScopes.get(item.symbol) ?? new Set<string>();
            const dominant = dominantScopes.get(item.path);
            declared = scopes.has("(top)") || Boolean(dominant && scopes.has(dominant));
          } else {
            declared = declaresSymbol(item.path, item.symbol) || reachableDeclares([item.path], item.symbol);
          }
        }
        if (!declared) missingSymbols.push(`${slot.surface} ${item.path} ${item.role} ${item.symbol}`);
      }
    }

    expect(webSlots, "web slot records").toBeGreaterThanOrEqual(20);
    expect(containerSlots, "web header graph records").toBe(1);
    expect(webSurfaces.size, "distinct classified web surfaces").toBeGreaterThanOrEqual(15);
    expect(hosts.size, "distinct web slot hosts").toBeGreaterThan(200);
    expect(validatedSymbols, "validated web slot binding symbols").toBeGreaterThanOrEqual(503);
    expect(retiredSymbols, "retired #40706 composer-essential symbols skipped").toBe(4);
    expect(missingSymbols, "every web slot binding symbol is declared or exported in production source").toEqual([]);
    for (const path of hosts) {
      const abs = join(REPO, path);
      expect(existsSync(abs), `${path} exists`).toBe(true);
      expect(statSync(abs).isFile(), `${path} is a regular file`).toBe(true);
      expect(statSync(abs).size, `${path} is non-empty`).toBeGreaterThan(0);
    }

    for (const migration of slots.migrations ?? []) {
      expectNonEmptyString(migration.from, "migration from");
      expectNonEmptyString(migration.to, "migration to");
      expect(migration.from).not.toBe(migration.to);
    }
  }, 30_000);

  it("static data-ui-placement scanner covers double/single quotes and template literals", () => {
    const scanned = staticPlacementIDs([
      '<div data-ui-placement="core/a" />',
      "<div data-ui-placement='core/b' />",
      '<div data-ui-placement={"core/c"} />',
      "<div data-ui-placement={'core/d'} />",
      "<div data-ui-placement={`core/e`} />",
      "<div data-ui-placement={`core/${dynamic}`} />",
      '<div data-ui-placement="protected/host" />',
    ].join("\n"));
    expect(scanned).toEqual(["core/a", "core/b", "core/c", "core/d", "core/e", "protected/host"]);
  });

  it("placement registry classifies every Web entry and every rendered data-ui-placement literal is declared", () => {
    const regions = Object.values(WEB_UI_PLACEMENT_REGISTRY).flat();
    const entries = new Set<string>();
    const migratedHosts: string[] = [];

    for (const region of regions) {
      expect(region.id, `region id ${region.id}`).toMatch(ID_PATTERN);
      expect(["grouped_nav", "ordered_items", "content_surface"]).toContain(region.kind);
      expect(["editable", "host_protected"]).toContain(region.access);
      if (region.kind === "content_surface" && region.access === "editable") expect(region.views).toBe("authorized");
      if (region.kind === "grouped_nav" || (region.kind === "ordered_items" && region.owner === "navigation")) {
        expect(region.owner).toBe("navigation");
        expectNonEmptyString(region.field, `navigation region ${region.id} field`);
      }
      const regionEntries = [
        ...("entries" in region && region.entries ? region.entries : []),
        ...("pendingEntries" in region && region.pendingEntries ? region.pendingEntries : []),
      ];
      for (const entry of regionEntries) {
        const id = typeof entry === "string" ? entry : entry.id;
        expect(id, `entry id ${id}`).toMatch(ID_PATTERN);
        expect(entries.has(id), `duplicate registry entry ${id}`).toBe(false);
        entries.add(id);
        if (typeof entry !== "string") {
          expectNonEmptyString(entry.management.labelKey, `${id} management label key`);
          expect(entry.management.route, `${id} management route`).toBeTruthy();
          expect(JSON.stringify(entry.management.route).length, `${id} management route is non-empty`).toBeGreaterThan(2);
        }
      }
      for (const path of "migratedHosts" in region && region.migratedHosts ? region.migratedHosts : []) {
        expect(path.startsWith("web/"), `registry host ${path} under web/`).toBe(true);
        expect(existsSync(join(REPO, path)), `registry host ${path} exists`).toBe(true);
        migratedHosts.push(path);
      }
    }
    expect(entries.size, "declared placement entry IDs").toBeGreaterThan(500);
    expect(migratedHosts.length, "declared migrated Web hosts").toBeGreaterThan(80);

    const literals = new Set<string>();
    const sources = walk(join(REPO, "web/src"), /\.(?:tsx?|jsx?)$/).map(repoPath).filter(isProductionWebSource);
    expect(sources.length, "production Web source files").toBeGreaterThan(500);
    for (const path of sources) {
      for (const id of staticPlacementIDs(source(path))) {
        if (id.startsWith("protected/")) {
          expect(id, `${path}: protected placement ID`).toMatch(/^protected\/[a-z0-9][a-z0-9.-]*$/);
          continue;
        }
        literals.add(id);
      }
    }
    expect(literals.size, "static core/module placement literals in Web sources").toBeGreaterThan(50);
    const undeclared = [...literals].filter((id) => !entries.has(id)).sort();
    expect(undeclared, "every static data-ui-placement literal must be declared in WEB_UI_PLACEMENT_REGISTRY").toEqual([]);
  });

  it("page-exemptions.json web records exist, stay disjoint from slot hosts and exclude protected names", () => {
    expect(Array.isArray(pageExemptions.pages)).toBe(true);
    expect(Array.isArray(pageExemptions.page_roots)).toBe(true);
    const hosts = webSlotHostPaths();
    expect(hosts.size, "web slot hosts").toBeGreaterThan(200);
    const seenPages = new Set<string>();

    for (const page of pageExemptions.pages) {
      expect(Object.keys(page).sort(), "page record fields").toEqual(["client", "path", "rationale"]);
      expectNonEmptyString(page.client, "page client");
      expectNonEmptyString(page.path, "page path");
      expectNonEmptyString(page.rationale, `page ${page.path} rationale`);
      expect(page.path.startsWith(`${page.client}/`), `${page.path} matches client ${page.client}`).toBe(true);
      expect(existsSync(join(REPO, page.path)), `${page.path} exists`).toBe(true);
      expect(statSync(join(REPO, page.path)).size, `${page.path} non-empty`).toBeGreaterThan(0);
      expect(seenPages.has(page.path), `duplicate page ${page.path}`).toBe(false);
      seenPages.add(page.path);
      if (page.client === "web") {
        expect(hosts.has(page.path), `${page.path} is a registered slot host`).toBe(false);
        expect(protectedSource(page.path), `${page.path} is a protected shell/conversation source`).toBe(false);
      }
    }

    const seenRoots = new Set<string>();
    for (const root of pageExemptions.page_roots) {
      const allowedKeys = root.exclude ? ["client", "exclude", "rationale", "root"] : ["client", "rationale", "root"];
      expect(Object.keys(root).sort(), "page_root fields").toEqual(allowedKeys);
      expectNonEmptyString(root.client, "page_root client");
      expectNonEmptyString(root.root, "page_root root");
      expectNonEmptyString(root.rationale, `page_root ${root.root} rationale`);
      expect(root.root.endsWith("/"), `${root.root} ends with /`).toBe(true);
      expect(root.root.startsWith(`${root.client}/`), `${root.root} matches client ${root.client}`).toBe(true);
      if (root.client === "web") {
        expect(existsSync(join(REPO, root.root)), `${root.root} exists`).toBe(true);
        expect(statSync(join(REPO, root.root)).isDirectory(), `${root.root} is a directory`).toBe(true);
      }
      expect(seenRoots.has(root.root), `duplicate page_root ${root.root}`).toBe(false);
      seenRoots.add(root.root);
      const excludes = (root.exclude ?? []).map((item) => item.replace(/\/$/, ""));
      for (const exclude of excludes) {
        expect(exclude.startsWith(root.root.replace(/\/$/, "")), `${exclude} stays under ${root.root}`).toBe(true);
        if (root.client === "web") expect(existsSync(join(REPO, exclude)), `exclude ${exclude} exists`).toBe(true);
      }
      if (root.client !== "web") continue;
      const excluded = (path: string) => excludes.some((exclude) => path === exclude || path.startsWith(`${exclude}/`));
      for (const host of hosts) {
        if (!host.startsWith(root.root) || excluded(host)) continue;
        throw new Error(`${host}: registered slot host falls under page_root ${root.root} without an explicit exclude`);
      }
      for (const file of walk(join(REPO, root.root), /\.(?:tsx|jsx)$/)) {
        const path = repoPath(file);
        if (!isProductionWebSource(path) || excluded(path)) continue;
        expect(protectedSource(path), `${path} is a protected name under page_root ${root.root} and must be excluded`).toBe(false);
      }
    }
  });

  it("region budgets and parent gates cover the Web scopes and stay structurally valid", () => {
    expect(Array.isArray(regionBudgets.regions)).toBe(true);
    expect(regionBudgets.regions.length).toBeGreaterThan(0);
    const budgetRegions = new Set<string>();
    const tiers = new Set(["core-high-density", "standalone-low-density"]);
    for (const row of regionBudgets.regions) {
      expect(Object.keys(row).sort(), "region budget fields").toEqual(["pinned_budget", "region", "tier"]);
      expect(row.region, `region budget id ${row.region}`).toMatch(ID_PATTERN);
      expect(tiers.has(row.tier), `region ${row.region} tier ${row.tier}`).toBe(true);
      expect(budgetRegions.has(row.region), `duplicate region budget ${row.region}`).toBe(false);
      budgetRegions.add(row.region);
      expect(row.pinned_budget && typeof row.pinned_budget === "object", `${row.region} pinned_budget`).toBe(true);
      expect(Object.keys(row.pinned_budget).length, `${row.region} scopes`).toBeGreaterThan(0);
      expect("web:compact" in row.pinned_budget && "web:regular" in row.pinned_budget, `${row.region} declares both web scopes`).toBe(true);
      for (const [scope, limit] of Object.entries(row.pinned_budget)) {
        expect(scope, `${row.region} scope ${scope}`).toMatch(/^(?:web|ios|macos|android|harmony):(?:compact|regular)$/);
        expect(Number.isInteger(limit) && limit >= 0, `${row.region} ${scope} limit ${limit}`).toBe(true);
        if (row.tier === "standalone-low-density") expect(limit, `${row.region} ${scope} low-density cap`).toBeLessThanOrEqual(2);
      }
    }
    expect(budgetRegions.size, "budgeted regions").toBeGreaterThan(50);

    const registryRegions = new Set(Object.values(WEB_UI_PLACEMENT_REGISTRY).flat().map((region) => region.id));
    expect(registryRegions.size, "registry region IDs").toBeGreaterThan(100);
    const registryBacked = [...budgetRegions].filter((region) => registryRegions.has(region)).sort();
    const serverOnly = [...budgetRegions].filter((region) => !registryRegions.has(region)).sort();
    expect(registryBacked, "region-budgets.json rows backed by WEB_UI_PLACEMENT_REGISTRY regions").toEqual([...REGISTRY_BUDGET_REGIONS].sort());
    expect(serverOnly, "region-budgets.json rows outside the Web registry").toEqual([...SERVER_ONLY_BUDGET_REGIONS].sort());

    expect(Array.isArray(parentGates.gates)).toBe(true);
    const gateKeys = new Set<string>();
    for (const gate of parentGates.gates) {
      const keys = Object.keys(gate).sort();
      expect(keys, "parent gate fields").toEqual(gate.entry ? ["entry", "parent_gate", "region"] : ["parent_gate", "region"]);
      expect(gate.region, `gate region ${gate.region}`).toMatch(ID_PATTERN);
      expect(budgetRegions.has(gate.region), `gate region ${gate.region} has a region budget row`).toBe(true);
      if (gate.entry !== undefined) expect(gate.entry, `gate entry ${gate.entry}`).toMatch(ID_PATTERN);
      if (typeof gate.parent_gate === "string") {
        expect(gate.parent_gate, `gate ${gate.parent_gate}`).toMatch(/^(?:feature:[a-z][a-z0-9_]*|module:[a-z][a-z0-9-]*)$/);
      } else {
        expect(["feature", "module"]).toContain(gate.parent_gate.kind);
        expectNonEmptyString(gate.parent_gate.id, "parent_gate id");
      }
      const key = `${gate.region}|${gate.entry ?? ""}`;
      expect(gateKeys.has(key), `duplicate parent gate ${key}`).toBe(false);
      gateKeys.add(key);
    }
    expect(parentGates.gates.length, "parent gates").toBeGreaterThan(0);

    // Every manifest path is read by this suite: keep the literals tied to the files they describe.
    for (const path of [SLOTS_PATH, PAGES_PATH, GATES_PATH, BUDGETS_PATH]) expect(existsSync(join(REPO, path)), `${path} exists`).toBe(true);
  });
});
