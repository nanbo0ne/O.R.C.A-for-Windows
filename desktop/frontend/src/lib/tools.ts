// Per-tool presentation helpers. The kernel forwards every tool call the same way
// (name + raw-JSON args + output); these turn that generic payload into the
// recognizable one-liner, inline diff, and collapsed outcome each tool deserves —
// the recognizable "card" vocabulary the desktop uses. Kept pure (no React, no
// highlight.js) so ToolCard stays a renderer and the main bundle stays light.

import { diffLines } from "./diff";
import { t, type Translator } from "./i18n";
import { extToLang } from "./lang";
import type { DictKey } from "../locales/en";

export interface ToolDiff {
  original: string;
  modified: string;
  lang: string;
  label?: string; // multi_edit labels each step ("edit 1", …)
}

function parse(args: string): Record<string, unknown> {
  try {
    const value: unknown = JSON.parse(args);
    return value && typeof value === "object" && !Array.isArray(value) ? value as Record<string, unknown> : {};
  } catch {
    return {};
  }
}

function str(a: Record<string, unknown>, key: string): string {
  return typeof a[key] === "string" ? (a[key] as string) : "";
}

// Dispatch precedes validation, including for rejected calls. Never use a raw
// shell, URI, directory, or command line as the fallback for a compact label.
function shellName(value: string): string {
  const shell = value.toLowerCase();
  if (shell === "powershell") return "PowerShell";
  return ["bash", "sh", "pwsh", "cmd"].includes(shell) ? shell : "";
}

function leaf(path: string): string {
  if (!path || path.trim() !== path || /[?#\x00-\x1f\u202a-\u202e\u2066-\u2069]/.test(path)) return "";
  if (/^[a-z][\w+.-]*:/i.test(path) && !/^[a-z]:[\\/]/i.test(path)) return "";
  const name = path.split(/[\\/]/).pop() ?? "";
  return name.length > 80 ? "" : name;
}

function commandName(command: string): string {
  const word = command.trim().match(/^(?:&\s+)?(?:"([^"]+)"|'([^']+)'|([^\s;&|<>]+))/);
  const executable = leaf(word?.[1] || word?.[2] || word?.[3] || "");
  return /^[a-z][\w.-]{0,63}$/i.test(executable) ? executable : "";
}

// Chat only. Reject the whole hint rather than truncating or redacting a
// potentially sensitive value into something that looks like a safe purpose.
function commandPurpose(raw: string): string {
  if (!raw || raw.length > 160 || Array.from(raw).length > 80) return "";
  const text = raw.normalize("NFKC");
  if (!/^[\p{L}\p{N} ,、()'-]+[。.]?$/u.test(text) || !/\p{L}/u.test(text)) return "";
  if (/password|passwd|secret|token|bearer|credential|cookie|authorization|api[ -]?key|private[ -]?key|\b(?:pwd|auth|key)\b|密码|密钥|凭据|令牌|口令|验证码/i.test(text)) return "";
  if (/\b(?:sk-|gh[pousr]-|xox[baprs]-|AKIA|ASIA[0-9A-Z]{16})|(?=[a-z0-9-]{24,})[a-z-]*\d/i.test(text)) return "";
  return raw.trim();
}

function sessionLabel(id: string): string {
  return /^[\w-]+$/.test(id) ? id.slice(0, 11) : "";
}

export function subjectOf(name: string, args: string): string {
  const a = parse(args);
  switch (name) {
    case "exec_command":
    case "host_command": {
      const program = commandName(str(a, "command"));
      const purpose = name === "exec_command" && program && commandPurpose(str(a, "description"));
      return [shellName(str(a, "shell")), program, purpose && t("tool.commandPurpose", { purpose })].filter(Boolean).join(" · ");
    }
    case "job_output":
    case "write_stdin":
    case "job_kill":
      return sessionLabel(str(a, "session_id"));
    case "workflow":
      return [str(a, "id"), Array.isArray(a.items) ? countOf(a.items.length, "tool.entryOne", "tool.entryOther") : ""].filter(Boolean).join(" · ");
    case "apply_patch":
      return leaf(str(a, "patch").match(/^\*\*\* (?:Update|Add|Delete) File: (.+)$/m)?.[1] ?? "");
    case "read_file":
    case "write_file":
    case "edit_file":
    case "multi_edit":
    case "view_image":
    case "read_pdf":
      return leaf(str(a, "path") || str(a, "file_path"));
    case "image_send":
    case "request_user_input_async":
      return "";
    case "present":
      return Array.isArray(a.paths) ? countOf(a.paths.length, "tool.entryOne", "tool.entryOther") : "";
    case "list_skills":
    case "tool_search":
    case "web_search":
      return str(a, "query");
    case "bash":
      return commandName(str(a, "command"));
    case "grep":
    case "glob":
      return str(a, "pattern") || str(a, "path");
    case "web_fetch":
      return str(a, "url");
    case "task":
      return str(a, "description") || str(a, "prompt");
    case "remember":
      return str(a, "name") || str(a, "description");
    case "todo_write":
    case "exit_plan_mode":
      return ""; // these get dedicated cards, not a subject line
    default:
      return str(a, "path") || str(a, "file_path");
  }
}

function inputScope(scope: Record<string, unknown>, stop: boolean) {
  const id = str(scope, "session_id");
  if (!/^[\w-]+$/.test(id)) return;
  const bytes = typeof scope.chars === "string" ? new TextEncoder().encode(scope.chars).length : scope.input_bytes;
  return {
    session_id: id,
    input_bytes: typeof bytes === "number" && Number.isSafeInteger(bytes) && bytes > 0 ? bytes : undefined,
    close_stdin: scope.close_stdin === true || undefined,
    stop: stop || scope.stop === true || undefined,
  };
}

// Never echo raw stdin, even in expanded details or malformed older calls.
export function toolArgsForDisplay(name: string, args: string): string {
  if (name !== "write_stdin" && name !== "job_kill") return args;
  const safe = inputScope(parse(args), name === "job_kill");
  return safe ? JSON.stringify(safe) : "";
}

interface ApprovalPresentation {
  summary: string;
  details: string;
  fields?: [string, string][];
  once: boolean;
}

// Display hints only. The host retains the authoritative scope and decides
// whether a session/persistent rule is valid; the UI never reconstructs it.
export function approvalPresentation(name: string, subject: string, tr: Translator = t): ApprovalPresentation {
  const scope = parse(subject);
  const value = (key: string) => str(scope, key);
  const view: ApprovalPresentation = {summary: "", details: subject, once: false};
  switch (name) {
    case "exec_command": {
      const shell = value("shell");
      const command = value("command");
      const dir = value("workdir");
      const program = commandName(command);
      view.summary = [shellName(shell) || tr("approval.defaultShell"), program || tr("approval.shellScript")].filter(Boolean).join(" · ");
      if (command) view.fields = [
        [tr("approval.command"), command],
        [tr("approval.workdir"), dir || "."],
        ["Shell", shell || tr("approval.defaultShell")],
      ];
      // The wire has no reusable flag. Suppress grants for ambiguous or
      // protected scopes; only the permission gate can authorize reuse.
      view.once = !shellName(shell) || !program || !dir ||
        /[;|&<>\r\n\x60]|\$\(|\b(?:bearer|passwd|password|token|secret|api[_-]?key|access[_-]?token|auth(?:orization)?|credential|cookie|sk-|ghp_)/i.test(command) ||
        /^(?:rm\s+-[a-z]*r|git\s+(?:push\s+.*-f|reset\s+--hard|clean\s+-f)|chmod\s+(?:-r\s+)?777|chown\s|sudo\s|mkfs|dd\s+if=|fdisk)/i.test(command.trim());
      break;
    }
    case "write_stdin":
    case "job_kill": {
      const safe = inputScope(scope, name === "job_kill");
      view.once = true;
      view.details = safe ? JSON.stringify(safe) : "";
      if (!safe) {
        view.summary = tr("approval.unknownSession");
        break;
      }
      const action = safe.stop ? tr("approval.stopProcess") :
        [safe.input_bytes ? tr("approval.writeBytes", {n: safe.input_bytes}) : "", safe.close_stdin ? tr("approval.closeInput") : ""]
          .filter(Boolean).join(" · ") || tr("approval.poll");
      view.summary = [action, sessionLabel(safe.session_id)].join(" · ");
      break;
    }
    case "image_send": {
      const model = value("destination_model") || (subject.startsWith("{") ? "" : subject);
      const from = value("fallback_from");
      const endpoint = value("destination_endpoint_id");
      const short = leaf(model);
      const digest = /^sha256:[0-9a-f]{64}$/i.test(endpoint) ? tr("approval.shortFingerprint", {id: endpoint.slice(7, 17)}) : "";
      view.summary = [tr(from ? "approval.sendFallback" : "approval.sendImage"), short, digest].filter(Boolean).join(" · ");
      view.once = true;
      if (model) {
        view.fields = [[tr("approval.destination"), model]];
        if (endpoint) view.fields.push([tr("approval.endpoint"), endpoint]);
        if (from) view.fields.push([tr("approval.fallbackFrom"), from]);
      }
      break;
    }
    case "apply_patch": {
      try {
        const paths: unknown = JSON.parse(subject);
        if (Array.isArray(paths) && paths.length && paths.every(p => typeof p === "string")) {
          view.summary = [leaf(paths[0]), tr("approval.fileCount", {n: paths.length})].filter(Boolean).join(" · ");
          view.fields = [[tr("approval.targets"), paths.join("\n")]];
        }
      } catch { /* The full legacy scope remains available only in details. */ }
      break;
    }
    case "view_image":
    case "read_pdf":
    case "read_file":
    case "write_file":
    case "edit_file":
    case "multi_edit":
      view.summary = leaf(subject);
      break;
    case "automation_edit":
    case "node_repl_exec":
    case "python_repl_exec":
      view.once = true;
      break;
    case "bash":
    case "host_command":
    case "powershell":
    case "cmd":
      view.summary = commandName(value("command") || subject);
      break;
    default:
      view.summary = subject.split("\n").find(line => line.trim())?.trim() ?? "";
  }
  return view;
}

// diffsFor returns the before/after pairs a writer tool's card renders inline:
// edit_file is one pair, write_file is an all-add (empty original), multi_edit is
// one pair per step. Returns [] for non-writers, so the card folds args/output
// away instead.
export function diffsFor(name: string, args: string): ToolDiff[] {
  const a = parse(args);
  const lang = extToLang(str(a, "path") || str(a, "file_path"));
  if (name === "edit_file") {
    if (typeof a.old_string === "string" && typeof a.new_string === "string") {
      return [{ original: a.old_string, modified: a.new_string, lang }];
    }
  }
  if (name === "write_file" && typeof a.content === "string") {
    return [{ original: "", modified: a.content, lang }];
  }
  if (name === "multi_edit" && Array.isArray(a.edits)) {
    const out: ToolDiff[] = [];
    (a.edits as unknown[]).forEach((e, i) => {
      const step = e as Record<string, unknown>;
      if (typeof step?.old_string === "string" && typeof step?.new_string === "string") {
        out.push({ original: step.old_string, modified: step.new_string, lang, label: `edit ${i + 1}` });
      }
    });
    return out;
  }
  return [];
}

export type TodoStatus = "pending" | "in_progress" | "completed";

export interface Todo {
  content: string;
  status: TodoStatus | string;
  activeForm?: string;
  level?: number; // 0 = phase, 1 = sub-step of the phase above it
}

// parseTodos pulls the task list out of a todo_write call's args.
export function parseTodos(args: string): Todo[] {
  try {
    const a = JSON.parse(args) as { todos?: Todo[] };
    return Array.isArray(a.todos) ? a.todos : [];
  } catch {
    return [];
  }
}

function plusMinus(original: string, modified: string): { add: number; del: number } {
  let add = 0;
  let del = 0;
  for (const r of diffLines(original, modified)) {
    if (r.type === "add") add++;
    else if (r.type === "del") del++;
  }
  return { add, del };
}

// lineCount counts lines, ignoring a single trailing newline so "a\n" reads as 1.
function lineCount(s: string): number {
  if (!s) return 0;
  const t = s.endsWith("\n") ? s.slice(0, -1) : s;
  return t === "" ? 0 : t.split("\n").length;
}

function nonEmptyLines(s: string): number {
  return s.split("\n").filter((l) => l.trim() !== "").length;
}

// countOf renders a localized "N <noun>" using the singular/plural key pair (zh
// collapses both to one form). Lives here, not the dict, so the counted phrasing
// stays a translation concern.
function countOf(n: number, one: DictKey, other: DictKey): string {
  return t(n === 1 ? one : other, { n });
}

function byteCount(n: unknown): n is number {
  return typeof n === "number" && Number.isSafeInteger(n) && n >= 0;
}

function archivedBytes(value: unknown): number {
  if (!value || typeof value !== "object" || Array.isArray(value)) return 0;
  const { ref, bytes, from_offset } = value as Record<string, unknown>;
  return typeof ref === "string" && ref.trim() && byteCount(from_offset) && byteCount(bytes) ? bytes : 0;
}

// summarize derives the one-line outcome shown under a finished card (the "⎿"
// secondary line) — counts from the args for writers, from the output for
// readers. "" means there's nothing worth a summary line.
export function summarize(name: string, args: string, output?: string, error?: string): string {
  if (error) return "";
  const a = parse(args);
  switch (name) {
    case "write_file":
      return countOf(lineCount(str(a, "content")), "tool.lineOne", "tool.lineOther");
    case "edit_file": {
      if (typeof a.old_string === "string" && typeof a.new_string === "string") {
        const { add, del } = plusMinus(a.old_string, a.new_string);
        return `+${add} -${del}`;
      }
      return "";
    }
    case "multi_edit": {
      const edits = Array.isArray(a.edits) ? (a.edits as Record<string, unknown>[]) : [];
      let add = 0;
      let del = 0;
      for (const e of edits) {
        if (typeof e?.old_string === "string" && typeof e?.new_string === "string") {
          const pm = plusMinus(e.old_string, e.new_string);
          add += pm.add;
          del += pm.del;
        }
      }
      return `${countOf(edits.length, "tool.editOne", "tool.editOther")} · +${add} -${del}`;
    }
  }

  if (!output) return "";
  switch (name) {
    case "read_file": {
      if (output.startsWith("(empty file)")) return t("tool.emptyFile");
      const arrows = (output.match(/→/g) || []).length;
      return countOf(arrows || lineCount(output), "tool.lineOne", "tool.lineOther");
    }
    case "grep":
      return countOf(nonEmptyLines(output), "tool.matchOne", "tool.matchOther");
    case "glob":
      return countOf(nonEmptyLines(output), "tool.fileOne", "tool.fileOther");
    case "ls":
      return countOf(nonEmptyLines(output), "tool.entryOne", "tool.entryOther");
    case "web_fetch":
      return output.split("\n", 1)[0].slice(0, 80);
    case "exec_command":
    case "job_output":
    case "job_kill":
    case "write_stdin": {
      const r = parse(output);
      const shell = shellName(str(r, "shell"));
      const running = r.status === "running" ? t("tool.commandRunning") : "";
      const exit = typeof r.exit_code === "number" ? t("tool.commandExit", { n: r.exit_code }) : running;
      const retained = archivedBytes(r.archive);
      const lost = r.total_dropped_bytes;
      return [
        shell, exit, r.has_more === true ? t("tool.moreOutput") : "",
        retained > 0 ? t("tool.commandArchived", { n: retained }) : "",
        byteCount(lost) && lost > 0 ? t("tool.commandLost", { n: lost }) : "",
      ].filter(Boolean).join(" · ");
    }
    case "workflow": {
      const rows = parse(output).items;
      if (!Array.isArray(rows)) return "";
      const finished = rows.filter((x) => x?.status === "done" || x?.status === "skipped").length;
      return t("tool.workflowProgress", { n: finished, total: rows.length });
    }
    case "host_command":
    case "bash":
      return output.trim() === "" ? t("tool.noOutput") : countOf(lineCount(output), "tool.lineOne", "tool.lineOther");
    default:
      return "";
  }
}
