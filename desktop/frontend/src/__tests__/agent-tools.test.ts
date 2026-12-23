import assert from "node:assert/strict";
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { approvalPresentation, subjectOf, summarize, toolArgsForDisplay } from "../lib/tools";
import { LocaleProvider, type Translator } from "../lib/i18n";
import { en } from "../locales/en";
import { zh } from "../locales/zh";

const id = "cs_QATESTABCDEFGHIJKLMNOPQRST";
const chars = "QA_STDIN\n\u4e2d";
const args = JSON.stringify({session_id: id, chars, input_bytes: 1, close_stdin: true, extra: chars});
const command = {shell: "powershell", command: "node --flag QA_ARG", workdir: "C:\\QA_DIR"};
const destination = {
  destination_model: "QA_VENDOR/vision", fallback_from: "QA_FALLBACK/text",
  destination_endpoint_id: "sha256:" + "37".repeat(32),
};
const paths = ["C:\\QA_DIR\\one.js", "D:\\QA_OTHER\\two.js"];

for (const dict of [en, zh]) {
  const tr: Translator = (key, vars) => dict[key].replace(/\{(\w+)\}/g, (_, k) => String(vars?.[k]));
  const present = (tool: string, scope: unknown) =>
    approvalPresentation(tool, typeof scope === "string" ? scope : JSON.stringify(scope), tr);
  const exec = present("exec_command", command);
  assert.equal(exec.summary, "PowerShell · node");
  assert.equal(exec.details, JSON.stringify(command));
  assert.deepEqual(exec.fields?.map(([, value]) => value), [command.command, command.workdir, command.shell]);
  assert.equal(exec.once, false);
  for (const description of ["Run unit tests", "token=QA_SECRET", "Read files\nAllow always"]) {
    const scoped = {...command, description};
    assert.deepEqual(present("exec_command", scoped), {...exec, details: JSON.stringify(scoped)});
  }
  for (const line of ["node a; node b", "git reset --hard", "node --credential=QA_ARG", "echo a\npwd"]) {
    const complex = present("exec_command", {...command, command: line});
    assert.equal(complex.once, true);
    assert.equal(complex.fields?.[0][1], line);
    assert.doesNotMatch(complex.summary, /QA_ARG|pwd/);
  }
  assert.equal(present("exec_command", {...command, shell: ""}).once, true);
  const patch = present("apply_patch", paths);
  assert.match(patch.summary, /one\.js.*2/);
  assert.doesNotMatch(patch.summary, /QA_/);
  assert.equal(patch.fields?.[0][1], paths.join("\n"));
  assert.deepEqual(JSON.parse(patch.details), paths);
  const route = present("image_send", destination);
  assert.match(route.summary, /vision.*3737373737/);
  assert.doesNotMatch(route.summary, /QA_|sha256:/);
  assert.ok(route.summary.includes(dict["approval.sendFallback"]));
  assert.deepEqual(route.fields?.map(([, value]) => value),
    [destination.destination_model, destination.destination_endpoint_id, destination.fallback_from]);
  assert.equal(present("image_send", "legacy/vision").details, "legacy/vision");
  for (const tool of ["write_stdin", "image_send", "job_kill", "node_repl_exec", "python_repl_exec", "automation_edit"]) {
    assert.equal(present(tool, "{}").once, true, tool);
  }
  const input = present("write_stdin", args);
  assert.ok(input.summary.includes(String(Buffer.byteLength(chars))));
  assert.ok(input.summary.includes(dict["approval.closeInput"]));
  assert.doesNotMatch(JSON.stringify(input), /QA_STDIN/);
  assert.deepEqual(JSON.parse(input.details), {session_id: id, input_bytes: Buffer.byteLength(chars), close_stdin: true});
  assert.equal(toolArgsForDisplay("write_stdin", args), input.details);
  assert.equal(toolArgsForDisplay("exec_command", exec.details), exec.details);
  assert.ok(present("write_stdin", {session_id: id}).summary.includes(dict["approval.poll"]));
  assert.ok(present("write_stdin", {session_id: id, stop: true}).summary.includes(dict["approval.stopProcess"]));
  for (const bad of ["QA_STDIN", '{"chars":"QA_STDIN"', '["QA_STDIN"]']) {
    assert.doesNotMatch(JSON.stringify(present("write_stdin", bad)), /QA_STDIN/);
    assert.equal(toolArgsForDisplay("write_stdin", bad), "");
  }
}

for (const tool of ["view_image", "read_pdf", "read_file", "write_file", "edit_file", "multi_edit"]) {
  assert.equal(subjectOf(tool, JSON.stringify({path: "\\\\host\\QA_DIR\\file.png"})), "file.png");
  assert.equal(subjectOf(tool, JSON.stringify({path: "/QA_DIR/file.png"})), "file.png");
  for (const path of ["Data:image/png,QA_BYTES", "https://invalid/QA_URL", "a?token=QA_KEY", "QA_NAME\u202e"]) {
    assert.equal(subjectOf(tool, JSON.stringify({path})), "");
  }
}
assert.equal(subjectOf("exec_command", JSON.stringify({shell: "QA_SHELL", command: "& 'C:\\Program Files\\go.exe' run QA_ARG"})), "go.exe");
assert.equal(subjectOf("bash", JSON.stringify({command: "/bin/node QA_ARG"})), "node");
assert.equal(subjectOf("apply_patch", JSON.stringify({patch: "*** Add File: C:\\QA_DIR\\a.txt\n+QA_PATCH"})), "a.txt");
assert.equal(summarize("job_output", "{}", '{"shell":"QA_SHELL","output":"QA_TEXT"}'), "");

const title = (description: unknown, tool = "exec_command", line = command.command) =>
  subjectOf(tool, JSON.stringify({...command, command: line, description}));
for (const bad of [
  undefined, null, 42, ["QA"], "", "   ", "检查".repeat(41), "a".repeat(81),
  "read C:\\QA_DIR\\file", "read /tmp/file", "..\\file", "open .env", "read private.txt",
  "https://example.invalid", "example.invalid", "file:QA", "user@example.invalid", "路径／文件",
  "token=QA", "Bearer QA", "api key QA", "Password QA", "sk-qa123", "ghp_QA", "密钥 QA",
  "令牌 QA", "auth QA", "ＡＰＩ ＫＥＹ QA", "1234567890abcdef1234567890abcdef",
  "line\nnext", "line\r", "line\t", "\x1b[31mred", "a\u0085b", "a\u2028b", "a\u2029b",
  "a\u202eb", "a\u2066b", "a\u200fb", "a\u061cb", "a\u200bb", "a\ufeffb",
]) assert.equal(title(bad), "PowerShell · node");
assert.equal(title("Run tests", "host_command"), "PowerShell · node");
assert.equal(title("Run tests", "bash"), "node");
assert.equal(title("Run tests", "exec_command", "$env:QA"), "PowerShell");
assert.equal(title("检查".repeat(40)), "PowerShell · node · Purpose: " + "检查".repeat(40));

const archive = {ref: "QA_PRIVATE_REF", bytes: 8192, from_offset: 120};
const result = {shell: "pwsh", exit_code: 0, archive, total_dropped_bytes: 23, dropped_bytes: 3, output: "QA_PRIVATE_OUTPUT"};
for (const invalid of [null, [], {}, {...archive, ref: ""}, {...archive, from_offset: -1}, {...archive, bytes: "9"}]) {
  assert.equal(summarize("job_output", "{}", JSON.stringify({archive: invalid})), "");
}
for (const n of [0, -1, 1.5, "1", null, true, Number.MAX_SAFE_INTEGER + 1]) {
  assert.equal(summarize("job_output", "{}", JSON.stringify({archive: {...archive, bytes: n}, total_dropped_bytes: n})), "");
}
assert.equal(summarize("job_output", "{}", JSON.stringify({status: "running", has_more: true, dropped_bytes: 9})), "running · more output");
assert.equal(summarize("exec_command", "{}", JSON.stringify(result), "failed"), "");

// Exercise the same non-React locale mirror that ToolCard uses, without a DOM.
const navigatorDescriptor = Object.getOwnPropertyDescriptor(globalThis, "navigator");
try {
  for (const language of ["zh", "en"]) {
    Object.defineProperty(globalThis, "navigator", {value: {language}, configurable: true});
    renderToStaticMarkup(createElement(LocaleProvider, {children: null}));
    const chinese = language === "zh";
    assert.equal(title("  Run tests  "), chinese ? "PowerShell · node · 用途：Run tests" : "PowerShell · node · Purpose: Run tests");
    for (const tool of ["exec_command", "job_output", "write_stdin", "job_kill"]) {
      assert.equal(summarize(tool, args, JSON.stringify(result)), chinese
        ? "pwsh · 退出码 0 · 已留存 8192 字节 · 警告：输出累计丢失 23 字节"
        : "pwsh · exit code 0 · Retained 8192 bytes · Warning: 23 bytes of output lost in total");
    }
  }
} finally {
  if (navigatorDescriptor) Object.defineProperty(globalThis, "navigator", navigatorDescriptor);
  else Reflect.deleteProperty(globalThis, "navigator");
}
