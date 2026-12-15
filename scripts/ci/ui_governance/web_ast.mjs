import { createInterface } from "node:readline";
import { createRequire } from "node:module";

const [, , compiler, version] = process.argv;
const ts = createRequire(import.meta.url)(compiler);

const functionNode = node => ts.isFunctionDeclaration(node) || ts.isFunctionExpression(node) || ts.isArrowFunction(node);
const jsx = node => ts.isJsxElement(node) || ts.isJsxSelfClosingElement(node);
const opening = node => node.openingElement ?? node;
const independent = name => /(?:Dialog|Modal|Form|Page)$|^(form|dialog)$/.test(name);
const controls = new Set(["Button", "IconButton", "button", "MenuItem", "DropdownMenu.Item", "DropdownMenuItem"]);
const branch = node => ts.isBinaryExpression(node) &&
  [ts.SyntaxKind.AmpersandAmpersandToken, ts.SyntaxKind.BarBarToken, ts.SyntaxKind.QuestionQuestionToken].includes(node.operatorToken.kind);

function unwrap(node) {
  while (node && (ts.isParenthesizedExpression(node) || ts.isAsExpression(node) ||
         ts.isSatisfiesExpression(node) || ts.isNonNullExpression(node) || ts.isJsxExpression(node))) node = node.expression;
  return node;
}

function ref(node) {
  node = unwrap(node);
  if (!node) return "";
  if (ts.isIdentifier(node) || ts.isStringLiteralLike(node) || ts.isNumericLiteral(node)) return node.text;
  if (ts.isPropertyAccessExpression(node)) return `${ref(node.expression)}.${node.name.text}`;
  return "";
}

function props(node) {
  const fields = ts.isObjectLiteralExpression(node) ? node.properties : opening(node).attributes.properties;
  return Object.fromEntries(fields.filter(field => field.name).map(field =>
    [field.name.text, unwrap(field.initializer ?? field.name)]));
}

function key(fields, names) {
  for (const name of names) {
    const value = ref(fields[name]);
    if (value) return `${name}=${value}`;
  }
  return "";
}

function lazyImport(node, imports) {
  if (!ts.isCallExpression(node)) return;
  const callee = ref(node.expression);
  if (!/^(React\.)?lazy$/.test(callee) && imports[callee]?.[1] !== "lazy") return;
  let load = unwrap(node.arguments[0]?.body);
  let name = "default";
  if (load && ts.isCallExpression(load) && load.expression.name?.text === "then") {
    const result = unwrap(load.arguments[0]?.body);
    if (result && ts.isObjectLiteralExpression(result)) name = props(result).default?.name?.text ?? name;
    load = load.expression.expression;
  }
  if (load && ts.isCallExpression(load) && load.expression.kind === ts.SyntaxKind.ImportKeyword &&
      load.arguments[0] && ts.isStringLiteralLike(load.arguments[0])) return [load.arguments[0].text, name];
}

function bindings(source) {
  const imports = Object.create(null), exports = Object.create(null), stars = [], functions = new Map();
  function declare(name, value) {
    value = unwrap(value);
    if (!value) return;
    const lazy = lazyImport(value, imports);
    if (lazy) imports[name] = lazy;
    if (ts.isCallExpression(value) && /^(React\.)?(memo|forwardRef)$/.test(ref(value.expression))) {
      value = value.arguments[0];
      if (value && ts.isIdentifier(value)) exports[name] = [null, value.text];
    }
    if (value && functionNode(value) && value.body) functions.set(name, value);
  }
  for (const statement of source.statements) {
    const path = statement.moduleSpecifier?.text;
    if (ts.isImportDeclaration(statement)) {
      const clause = statement.importClause;
      if (clause?.name) imports[clause.name.text] = [path, "default"];
      for (const item of clause?.namedBindings?.elements ?? []) imports[item.name.text] = [path, (item.propertyName ?? item.name).text];
    } else if (ts.isExportDeclaration(statement)) {
      if (!statement.exportClause) stars.push(path);
      for (const item of statement.exportClause?.elements ?? []) exports[item.name.text] = [path, (item.propertyName ?? item.name).text];
    } else if (ts.isVariableStatement(statement)) {
      for (const item of statement.declarationList.declarations) declare(item.name.text, item.initializer);
    } else if (ts.isFunctionDeclaration(statement)) {
      const name = statement.name?.text ?? "default";
      declare(name, statement);
      if (statement.modifiers?.some(token => token.kind === ts.SyntaxKind.DefaultKeyword)) exports.default = [null, name];
    } else if (ts.isExportAssignment(statement)) {
      if (ts.isIdentifier(statement.expression)) exports.default = [null, statement.expression.text];
      else declare("default", statement.expression);
    }
  }
  return { imports, exports, stars, functions };
}

function scope(body, offers) {
  const values = new Map(), writes = new Map(), returns = [];
  let projected = false;
  function visit(node, guarded) {
    if (functionNode(node) || jsx(node)) return;
    if (ts.isVariableDeclaration(node) && node.initializer) values.set(node.name.text, node.initializer);
    if (ts.isReturnStatement(node)) { returns.push([node.expression, guarded]); return; }
    if (ts.isIfStatement(node)) {
      visit(node.thenStatement, true);
      if (node.elseStatement) visit(node.elseStatement, true);
      return;
    }
    if (ts.isBlock(node)) {
      for (const statement of node.statements) {
        visit(statement, guarded);
        if (ts.isIfStatement(statement)) {
          const arm = statement.thenStatement;
          if (ts.isReturnStatement(arm) || (ts.isBlock(arm) && arm.statements.some(ts.isReturnStatement))) guarded = true;
        }
      }
      return;
    }
    if (branch(node)) { visit(node.right, true); return; }
    if (ts.isCallExpression(node) && ref(node.expression) === "resolveConversationHeaderPlacements" &&
        ref(node.arguments[1]) === offers) projected = true;
    if (ts.isBinaryExpression(node) && node.operatorToken.kind === ts.SyntaxKind.EqualsToken &&
        ts.isIdentifier(node.left)) values.set(node.left.text, node.right);
    if (ts.isCallExpression(node) && ["push", "unshift"].includes(node.expression.name?.text)) {
      const name = ref(node.expression.expression);
      if (!writes.has(name)) writes.set(name, []);
      for (const arg of node.arguments) writes.get(name).push([arg, guarded]);
    }
    ts.forEachChild(node, child => visit(child, guarded));
  }
  if (ts.isBlock(body)) visit(body, false);
  else returns.push([body, false]);
  return { values, writes, returns, projected };
}

function headerBinding(source) {
  const constants = new Map();
  for (const statement of source.statements) {
    if (!ts.isVariableStatement(statement)) continue;
    for (const item of statement.declarationList.declarations) {
      const value = unwrap(item.initializer);
      if (value && ts.isStringLiteralLike(value)) constants.set(item.name.text, value.text);
      if (item.name.text !== "conversationHeaderPlacementBinding" || !value || !ts.isObjectLiteralExpression(value)) continue;
      const { region, entries } = props(value);
      if (constants.get(ref(region)) !== "core/conversation.header" || !entries || !ts.isObjectLiteralExpression(entries)) continue;
      const keys = entries.properties.map(field => ref(field.name?.expression));
      return Object.fromEntries(keys.filter(name => constants.has(name)).map(name => [name, constants.get(name)]));
    }
  }
  return {};
}

function analyze(path, text, config) {
  const { container, builders, bindings: display } = config;
  const host = path === container.path;
  const source = ts.createSourceFile(path, text, ts.ScriptTarget.Latest, true);
  const error = source.parseDiagnostics[0];
  const line = node => source.getLineAndCharacterOfPosition(node.getStart(source)).line + 1;
  if (error) throw new Error(`${path}:${source.getLineAndCharacterOfPosition(error.start).line + 1}: ${error.messageText}`);
  const { imports, exports, stars, functions } = bindings(source);
  const components = Object.create(null), supplied = [];
  function tag(node) {
    const local = ref(opening(node).tagName);
    const imported = imports[local]?.[1];
    return imported && imported !== "default" ? imported : local;
  }
  const transparent = name => /^(React\.)?(Suspense|Fragment)$/.test(name);

  function collect(body, slots, array) {
    const { values, writes, returns, projected } = scope(body, builders.offers);
    const entries = [], resolving = new Set();
    const roots = new Set([...builders.menu, builders.offers]);
    function walk(node, guarded = false, surface = "") {
      node = unwrap(node);
      if (!node) return;
      const next = (child, conditional = guarded) => walk(child, conditional, surface);
      if (ts.isConditionalExpression(node)) {
        next(node.whenTrue, true);
        next(node.whenFalse, true);
      } else if (branch(node)) {
        next(node.right, true);
      } else if (ts.isIdentifier(node)) {
        if (slots && surface && node.text === builders.offers) {
          entries.push({ surface, name: "action", id: "unfiltered offers", guarded, line: line(node) });
        } else if (!slots || !surface || !roots.has(node.text)) variable(node.text, guarded, surface);
      } else if (ts.isArrayLiteralExpression(node)) {
        node.elements.forEach(item => next(item));
      } else if (ts.isSpreadElement(node)) {
        next(node.expression);
      } else if (surface && ts.isCallExpression(node) && node.expression.name?.text === "concat") {
        next(node.expression.expression);
        node.arguments.forEach(item => next(item));
      } else if (ts.isCallExpression(node) && ["map", "flatMap"].includes(node.expression.name?.text)) {
        const callback = node.arguments[0];
        if (callback && functionNode(callback)) {
          for (const [result, condition] of scope(callback.body).returns) next(result, guarded || condition);
        }
      } else if (surface === "overflow" && ts.isCallExpression(node) && ts.isIdentifier(node.expression) &&
                 (ts.isArrayLiteralExpression(node.parent) || ts.isCallExpression(node.parent))) {
        entries.push({ surface, name: "action", id: `factory=${ref(node.expression)}`, guarded, line: line(node) });
      } else if (surface && ts.isObjectLiteralExpression(node)) {
        const fields = props(node);
        if (surface === "panel") {
          walk(fields.openPage, guarded, "panel launcher");
          for (const field of ["lead", "beside", "eyebrow"]) walk(fields[field], guarded, "toolbar");
          walk(fields.items, guarded, "overflow");
          return;
        }
        const id = key(fields, ["id", "key", "icon", "onSelect", "onClick"]);
        const offer = projected && surface === "offers" && fields.id && ts.isIdentifier(fields.id) ? imports[fields.id.text] : null;
        if (id || fields.onSelect || fields.onClick) entries.push({ surface, name: "action", id, offer, guarded, line: line(node) });
      } else if (ts.isJsxFragment(node)) {
        node.children.forEach(child => next(child));
      } else if (jsx(node)) {
        const name = tag(node), fields = props(node);
        const local = ref(opening(node).tagName);
        if (!slots && (name === "ChatView" || name === "Header") && (imports[local] || host)) {
          const embedded = fields.embedded;
          if (name === "ChatView" && embedded && (ts.isJsxAttribute(embedded.parent) || embedded.kind === ts.SyntaxKind.TrueKeyword)) return;
          const start = entries.length;
          if (!fields.panel || !ts.isObjectLiteralExpression(fields.panel)) {
            walk(name === "ChatView" ? fields.headerActions : fields.actions);
          }
          walk(fields.panel, false, "panel");
          if (entries.length > start) supplied.push({ local, mounts: entries.splice(start) });
          return;
        }
        if (independent(name) && surface !== "panel launcher") return;
        const interactive = controls.has(name) || /^(a|input|select|textarea)$/.test(name) || !!fields.onClick;
        const children = node.children ?? [];
        let mount;
        if (!transparent(name) && (interactive || /^[A-Z]/.test(name))) {
          const id = key(fields, ["data-ui-placement", "placementId", "id", "key", "icon", "onClick", "onSelect"]);
          const primitive = controls.has(name) || [display.menu, display.toolbar, display.shell].includes(name);
          mount = { name, local, id, hint: key(fields, ["testId", "data-testid"]), interactive, primitive, guarded, bucket: surface || "toolbar", line: line(node) };
          entries.push(mount);
        }
        if (name === display.shell) next(fields.end);
        if (name === display.toolbar) {
          walk(fields.actions ?? fields.action, guarded, "toolbar actions");
          return;
        }
        if (independent(name)) return;
        if (name === display.menu) walk(fields.items, guarded, "overflow");
        if (transparent(name)) next(fields.fallback, true);
        const start = entries.length;
        if (name === display.menu) children.forEach(child => walk(child, guarded, "overflow"));
        else if (!controls.has(name)) children.forEach(child => next(child));
        if (mount) mount.wrapper = entries.length > start;
      }
    }
    function variable(name, guarded, surface) {
      if (resolving.has(name)) return;
      resolving.add(name);
      walk(values.get(name), guarded, surface);
      for (const [arg, conditional] of writes.get(name) ?? []) walk(arg, guarded || conditional, surface);
      resolving.delete(name);
    }
    if (array) {
      variable(array, false, "actions");
    } else if (slots) {
      for (const root of slots) {
        let guarded = returns.some(([result, condition]) => condition && result &&
          result.pos <= root.pos && root.end <= result.end);
        for (let parent = root.parent; parent && parent !== body; parent = parent.parent) {
          if (branch(parent) || ts.isConditionalExpression(parent)) guarded = true;
        }
        walk(root, guarded);
      }
      if (host) {
        for (const name of roots) variable(name, false, name === builders.offers ? "offers" : "overflow");
      }
    } else {
      for (const [result, guarded] of returns) walk(result, guarded);
    }
    return entries;
  }

  let slot;
  const headerOwner = host ? container.component : container.shellHeaders[path];
  if (headerOwner) {
    const owner = functions.get(headerOwner);
    const headers = new Set();
    let bound = false;
    function find(node) {
      if (jsx(node) && independent(tag(node))) return;
      if (jsx(node) && tag(node) === container.element) headers.add(node);
      if (jsx(node) && (host ? tag(node) === display.toolbar && props(node).actions : tag(node) === display.shell)) {
        bound = !!ts.findAncestor(node, parent => headers.has(parent)) || bound;
      }
      ts.forEachChild(node, find);
    }
    if (owner) find(owner.body);
    if (!bound) throw new Error(`${path}: header action slot not found in ${headerOwner}`);
    slot = collect(owner.body, headers);
  }
  for (const [name, component] of functions) {
    if ((name === "default" || /^[A-Z]/.test(name)) && component.body) components[name] = collect(component.body);
  }
  for (const [name, array] of Object.entries(builders.arrays[path] ?? {})) {
    const builder = functions.get(name);
    if (!builder) throw new Error(`${path}: missing action builder ${name}`);
    components[name] = collect(builder.body, null, array);
  }
  const registered = path === display.placements ? headerBinding(source) : undefined;
  return { imports, exports, stars, components, slot, supplied, registered };
}

for await (const line of createInterface({ input: process.stdin })) {
  try {
    if (version && ts.version !== version) throw new Error(`Expected TypeScript ${version}, found ${ts.version}; reinstall in the trusted web directory`);
    const { config, files } = JSON.parse(line);
    const summaries = Object.entries(files).map(([path, text]) => [path, analyze(path, text, config)]);
    console.log(JSON.stringify({ files: Object.fromEntries(summaries) }));
  } catch (error) {
    console.log(JSON.stringify({ error: error.message }));
  }
}
