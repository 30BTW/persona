// Presentation and proportional confirmation. Policy risk classification stays in approvalImpact (unloosened).
import { approvalImpact, type ApprovalImpact } from "./approval-impact";
import { PERSONA_SERVERS } from "./compatibility";
import type { Interaction } from "./types";

type Impact = ApprovalImpact | "local_read" | "local_change";
type Action = { verb: string; impact: Impact };
const effect = (verb: string, impact: Impact): Action => ({ verb, impact });
const localRead = effect("read_files", "local_read");
const localChange = effect("edit_files", "local_change");
const remoteRead = effect("remote_read", "remote_read");
const unknown = effect("unknown", "unknown");

const shellTools = ["Bash", "exec_command", "shell"];
const localFileTools = new Set(["Read", "Write", "Edit", "MultiEdit", "NotebookEdit", "apply_patch", "Grep", "Glob"]);
const shells = ["sh", "bash", "zsh"];
const rank: Impact[] = ["irreversible", "money", "in_person", "deploy", "publish", "push", "send", "external", "remote_read", "unknown", "local_change", "local_read"];
const DANGEROUS_CONFIRM_IMPACTS: ReadonlySet<ApprovalImpact> = new Set([
  "irreversible", "money", "in_person", "deploy", "publish", "push", "send", "external",
]);
const READ_ONLY_COMMANDS = new Set([
  "ls", "cat", "head", "tail", "wc", "rg", "grep", "egrep", "fgrep", "pwd",
  "stat", "file", "du", "df", "tree", "diff", "cmp", "comm", "uniq", "cut", "tr",
  "nl", "column", "fold", "rev", "paste", "expand", "unexpand", "od", "hexdump",
  "xxd", "strings", "shasum", "sha256sum", "sha512sum", "md5", "md5sum", "cksum",
  "readlink", "realpath", "basename", "dirname", "which", "whereis", "type",
  "id", "whoami", "uname", "uptime", "date", "hostname", "printenv", "jq",
]);
const DESTRUCTIVE_DISK_COMMANDS = new Set(["dd", "mkfs", "fdisk", "diskutil", "parted", "wipefs"]);
const basename = (program: string) => program.split(/[\\/]/).at(-1)?.replace(/\.exe$/i, "") ?? "";

/** Tokenizes literal shell commands for presentation and proportional confirmation, allowing home-relative `~` paths
 *  while rejecting substitution, redirection, and shell evaluation. */
function literalActionCommands(source: string): string[][] | null {
  const tokens = /[ \t]+|&&|\|\||[;|\n]|(?:[\w~./:@%,+=*-]+|'[^']*'|"[^"\\$`]*"|\\[\w-])+/gy;
  const commands: string[][] = [];
  let words: string[] = [];
  let offset = 0;
  for (const [token] of source.matchAll(tokens)) {
    offset += token.length;
    if (/^[ \t]/.test(token)) continue;
    if (/^[;&|\n]/.test(token)) {
      if (!words.length) return null;
      commands.push(words);
      words = [];
    } else {
      words.push(token.replace(/'([^']*)'|"([^"]*)"|\\([\w-])/g, (_, single, double, escaped) => single ?? double ?? escaped));
    }
  }
  if (offset !== source.length || (!words.length && !source.endsWith(";"))) return null;
  if (words.length) commands.push(words);
  return commands;
}

export function approvalCommand(ix: Interaction): string | string[] | undefined {
  if (!ix.gated_command && !shellTools.includes(ix.tool_name ?? "")) return;
  const input = ix.tool_input;
  if (input?.command !== undefined && input.cmd !== undefined) return;
  const value = input?.command ?? input?.cmd;
  if (typeof value === "string") return value;
  if (Array.isArray(value) && value.length && value.every(v => typeof v === "string")) return value;
}

function gitAction(args: string[]): Action {
  let index = 0;
  while (args[index] === "-C" && args[index + 1]) index += 2;
  const [verb, ...flags] = args.slice(index);
  switch (verb) {
    case "push": return effect("push", "push");
    case "send-email": return effect("send", "send");
    case "fetch": case "ls-remote": return remoteRead;
    case "pull": return effect("git_pull", "external");
    case "reset": return effect("git_reset", flags.includes("--hard") ? "irreversible" : "local_change");
    case "rebase": return effect("git_rebase", "local_change");
    case "checkout": case "switch": return effect("git_checkout", flags.includes("--force") || flags.includes("-f") || flags.includes("--") ? "irreversible" : "local_change");
    case "clean": return flags.some(f => f === "--force" || /^-[a-zA-Z]*f/.test(f)) ? effect("delete_files", "irreversible") : effect("git_read", "local_read");
    case "status": case "diff": case "log": case "show": case "rev-parse": case "describe": case "ls-files": case "blame": case "shortlog":
      return effect("git_read", "local_read");
    case "branch":
      return flags.length === 0 || flags.every(f => /^(?:-[arvl]|--all|--remotes|--list|--show-current|--contains|--no-contains|--merged|--no-merged|--sort=.*|--format=.*|-v+)$/.test(f))
        ? effect("git_read", "local_read")
        : flags.some(f => f === "-D" || f === "-d" || f === "--delete") ? effect("delete_files", "irreversible") : effect("git_edit", "local_change");
    case "tag":
      return flags.every(f => /^(?:-l|--list|-n\d*|--contains|--no-contains|--merged|--no-merged|--sort=.*|--format=.*)$/.test(f))
        ? effect("git_read", "local_read")
        : flags.some(f => f === "-d" || f === "--delete") ? effect("delete_files", "irreversible") : effect("git_edit", "local_change");
    case "add": case "commit": case "merge": return effect("git_edit", "local_change");
    default: return unknown;
  }
}

function findAction(args: string[]): Action {
  for (const a of args) {
    if (a === "-exec" || a === "-execdir" || a === "-ok" || a === "-okdir") return unknown;
    if (a === "-delete") return effect("delete_files", "irreversible");
    if (a === "-fprint" || a === "-fprint0" || a === "-fprintf" || a === "-fls") return effect("write_files", "local_change");
  }
  return localRead;
}

function sortAction(args: string[]): Action {
  for (const a of args) {
    if (/^--compress-program(?:=|$)/.test(a)) return unknown;
    if (/^(?:-o|--output(?:=|$))/.test(a)) return effect("write_files", "local_change");
  }
  return localRead;
}

function shellAction([program, ...args]: string[]): Action {
  const name = basename(program);
  const [verb, action] = args;
  if (name === "git") return gitAction(args);
  if (["rm", "rmdir", "unlink", "shred", "srm"].includes(name)) return effect("delete_files", "irreversible");
  if (DESTRUCTIVE_DISK_COMMANDS.has(name) || name.startsWith("mkfs.")) return effect("irreversible", "irreversible");
  if (["sudo", "su", "doas"].includes(name)) return effect("elevated_command", "irreversible");
  if (name === "mv") return effect("move_files", "local_change");
  if (["chmod", "chown", "chgrp"].includes(name)) return effect("file_access", "local_change");
  if (["ssh", "scp", "sftp", "rsync"].includes(name)) return effect("remote_command", "external");
  if (name === "curl" || name === "wget") {
    if (args.some(a => /^(?:-K|--config|-i$|--input-file|-e$|--execute)/.test(a)) && name === "wget" ||
        name === "curl" && args.some(a => /^(?:-K|--config)/.test(a))) return unknown;
    if (args.some(a => /^(?:--(?:data|form|upload-file|json|post-|body-)|-[dFT]|-X(?!GET)|--method(?:=|$)|--request(?:=|$))/.test(a))) {
      return effect("remote_request", "external");
    }
    if (name === "wget" || args.some(a => /^(?:-[oO]|--output|--remote-name)/.test(a))) return effect("download", "remote_read");
    return remoteRead;
  }
  if ((name === "docker" && verb === "push") || (["npm", "pnpm", "yarn", "cargo", "gem", "bun"].includes(name) && verb === "publish") ||
      (name === "twine" && verb === "upload") || (name === "gh" && verb === "release" && ["create", "upload"].includes(action))) return effect("publish", "publish");
  if ((["vercel", "netlify", "firebase", "wrangler"].includes(name) && verb === "deploy") ||
      (name === "kubectl" && (["apply", "delete", "replace", "set", "patch", "scale"].includes(verb) ||
        (verb === "rollout" && ["restart", "undo", "pause", "resume"].includes(action)))) ||
      (name === "terraform" && ["apply", "destroy"].includes(verb)) ||
      (name === "helm" && ["install", "upgrade", "uninstall"].includes(verb))) return effect("deploy", "deploy");
  if (name === "kubectl" && (["get", "describe", "logs"].includes(verb) || (verb === "rollout" && ["status", "history"].includes(action)))) return remoteRead;
  if (name === "gh" || name === "glab") {
    if (verb === "api") {
      return args.slice(1).some(a => /^(?:-[fFX]|--(?:field|raw-field|input|method))/.test(a)) ? effect("remote_request", "external") : remoteRead;
    }
    if (["issue", "pr", "mr"].includes(verb) && ["comment", "review", "create", "note"].includes(action)) return effect("send", "send");
    if (["issue", "pr", "mr", "repo", "release", "run"].includes(verb) && ["view", "list", "status", "checks", "diff"].includes(action)) return remoteRead;
    if (["merge", "close", "reopen", "edit", "delete", "update"].includes(action)) return effect("remote_change", "external");
    return unknown;
  }
  if (name === "lark-cli") {
    if (verb === "im" && /^(?:\+(?:send|reply)|\+messages-(?:send|reply)|messages\.(?:create|reply))$/.test(action)) return effect("send", "send");
    if (["+search", "+fetch", "+list", "+get", "status"].includes(action) || /(?:\.|-)(?:list|get|search)$/.test(action)) return remoteRead;
    if (/^(?:\+(?:update|create|delete)|[\w.-]+[.-](?:update|create|delete))$/.test(action)) return effect("remote_change", "external");
    return unknown;
  }
  if (["mail", "mailx", "sendmail"].includes(name)) return effect("send", "send");
  if (name === "find") return findAction(args);
  if (name === "sort") return sortAction(args);
  if (READ_ONLY_COMMANDS.has(name)) return localRead;
  if (name === "env" && args.length === 0) return localRead;
  if (name === "command" && (verb === "-v" || verb === "-V")) return localRead;
  if ((["npm", "pnpm", "yarn", "bun"].includes(name) && ["test", "lint", "typecheck", "check"].includes(verb)) ||
      (name === "go" && ["test", "vet"].includes(verb)) ||
      (name === "cargo" && ["test", "check", "clippy"].includes(verb)) ||
      (name === "swift" && verb === "test") ||
      ["pytest", "vitest", "jest"].includes(name)) return effect("run_tests", "local_change");
  if (["mkdir", "touch", "cp"].includes(name)) return effect("write_files", "local_change");
  if (name === "echo" || name === "printf") return effect("display_text", "local_read");
  if (name === "cd") return effect("change_directory", "local_read");
  return unknown;
}

function commandActions(ix: Interaction): Action[] {
  const command = approvalCommand(ix);
  if (!command || ix.tool_input?.env || ix.tool_input?.shell) return [unknown];
  const wrapped = Array.isArray(command) && command.length === 3 && shells.includes(basename(command[0])) && /^-l?c$/.test(command[1]);
  const source = typeof command === "string" ? command : wrapped ? command[2] : undefined;
  const commands = source === undefined ? [command as string[]] : literalActionCommands(source.trim());
  if (!commands?.length) return [unknown];
  const hasRemoteFetch = commands.some(([prog]) => ["curl", "wget"].includes(basename(prog)));
  const hasShellExec = commands.some(([prog]) => shells.includes(basename(prog)));
  if (hasRemoteFetch && hasShellExec) return [effect("remote_command", "irreversible")];
  const actions = commands.map(shellAction);
  // A directory change just sets the context for the action that follows.
  return actions.length > 1 ? actions.filter(a => a.verb !== "change_directory") : actions;
}

const toolActions: Record<string, Action> = {
  Read: localRead, Grep: localRead, Glob: localRead,
  Write: effect("write_files", "local_change"), Edit: localChange, MultiEdit: localChange, NotebookEdit: localChange,
  WebFetch: remoteRead, WebSearch: remoteRead,
  kb_get: localRead, kb_search: localRead, kb_update: localChange,
  todo_create: effect("create_todo", "local_change"), todo_update: effect("edit_todo", "local_change"),
  todo_complete: effect("edit_todo", "local_change"), todo_delete: effect("delete_todo", "irreversible"),
  persona_settings: effect("settings", "local_change"),
  phone_calendar_create_event: effect("calendar", "external"), phone_calendar_update_event: effect("calendar", "external"),
  phone_calendar_delete_event: effect("calendar_delete", "irreversible"),
  phone_reminders_create: effect("reminder", "local_change"), phone_reminders_update: effect("reminder", "local_change"),
  mail_move: effect("move_mail", "external"), mail_read: remoteRead, mail_search: remoteRead,
  conversation_send: effect("send", "send"), file_transfer: effect("transfer", "external"),
};

function patchActions(raw: unknown): Action[] {
  if (typeof raw !== "string" || !raw.trim().startsWith("*** Begin Patch\n") || !raw.trim().endsWith("\n*** End Patch")) return [unknown];
  const actions: Action[] = [];
  if (/^\*\*\* Add File: /m.test(raw)) actions.push(effect("write_files", "local_change"));
  if (/^\*\*\* Update File: /m.test(raw)) actions.push(localChange);
  if (/^\*\*\* Delete File: /m.test(raw)) actions.push(effect("delete_files", "irreversible"));
  if (/^\*\*\* Move to: /m.test(raw)) actions.push(effect("move_files", "local_change"));
  return actions.length ? actions : [unknown];
}

/** A tool's name without its `mcp__<server>__` prefix when the server is Persona, under its current or an older name. */
function personaToolName(tool: string): string {
  const prefix = /^mcp__(.+?)__/.exec(tool);
  return prefix && PERSONA_SERVERS.has(prefix[1]) ? tool.slice(prefix[0].length) : tool;
}

/** A shell card's actions under the manager's proof that its command only reads (`docs/protocol/protocol.md`,
 *  "Read-only commands"): this page's names where it reads them all as reads, else one inspection. The proof settles
 *  only what this page cannot read: without it, or where this page reads an effect, the card keeps its own actions. */
function provenReadActions(ix: Interaction): Action[] | undefined {
  if (ix.read_only_command !== true || ix.kind !== "permission" || ix.gated_command || !shellTools.includes(ix.tool_name ?? "")) return;
  const own = commandActions(ix);
  if (own.some(a => a.impact !== "local_read" && a.impact !== "unknown")) return;
  return own.every(a => a.impact === "local_read") ? own : [localRead];
}

export function approvalAction(ix: Interaction): { verbs: string[]; impact: Impact; complex: boolean } {
  const tool = ix.tool_name ?? "";
  const policyImpact = approvalImpact(ix);
  const proven = provenReadActions(ix);
  let actions: Action[];
  if (ix.editable_text !== undefined || ix.sender_options?.length) actions = [effect("send", "send")];
  else if (proven) actions = proven;
  else if (ix.gated_command || shellTools.includes(tool)) actions = commandActions(ix);
  else if (tool === "apply_patch") actions = patchActions(ix.tool_input?.input);
  else {
    const name = personaToolName(tool);
    actions = [Object.hasOwn(toolActions, name)
      ? toolActions[name]
      : policyImpact === null && ix.kind === "permission"
        ? effect("unknown", "local_change")
        : policyImpact && policyImpact !== "unknown"
          ? effect(policyImpact, policyImpact)
          : unknown];
  }
  const verbs = [...new Set(actions.map(({ verb }) => verb))];
  if (verbs.length === 0) verbs.push("change_directory");
  const impacts = new Set(actions.map(({ impact }) => impact));
  if (policyImpact && policyImpact !== "unknown") impacts.add(policyImpact);
  if (ix.outward_write) impacts.add("external");
  const impact = rank.find(risk => impacts.has(risk)) ?? "local_read";
  const complex = !proven && (impacts.has("unknown") || verbs.length > 2 || ix.gated_command?.risk === "unknown" ||
    (policyImpact === "unknown" && localFileTools.has(tool)));
  return { verbs, impact, complex };
}

/** Proportional confirmation gate for approval cards without loosening approvalImpact:
 *  - Read-only and ordinary recognized local commands approve in one click.
 *  - Genuinely dangerous operations (destructive, external, push, publish, deploy, send, money, in-person)
 *    and truly unrecognized/opaque commands still require a second confirmation. */
export function confirmationImpact(ix: Interaction): ApprovalImpact | null {
  const policyImpact = approvalImpact(ix);
  if (ix.kind === "screen") return policyImpact;
  if (ix.kind !== "permission") return null;
  const action = approvalAction(ix);
  if (policyImpact && DANGEROUS_CONFIRM_IMPACTS.has(policyImpact)) return policyImpact;
  if (action.impact !== "local_read" && action.impact !== "local_change" && DANGEROUS_CONFIRM_IMPACTS.has(action.impact)) {
    return action.impact;
  }
  if (!policyImpact) return null;
  if (ix.gated_command && ix.gated_command.risk !== "read") return policyImpact;
  if (ix.fields?.length) return policyImpact;
  if ((action.impact === "local_read" || action.impact === "local_change" || action.impact === "remote_read") && !action.complex) {
    return null;
  }
  return policyImpact;
}
