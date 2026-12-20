import assert from "node:assert/strict";
import { register } from "node:module";
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { LocaleProvider } from "../lib/i18n";

// The plan card imports a stylesheet. Node renders markup without a CSS loader.
register("data:text/javascript," + encodeURIComponent(`
  export function load(url, context, next) {
    return url.endsWith(".css") ? { format: "module", source: "", shortCircuit: true } : next(url, context);
  }
`));
const { ApprovalModal } = await import("../components/ApprovalModal");

function render(tool: string, subject: string, language = "en") {
  const saved = Object.getOwnPropertyDescriptor(globalThis, "navigator");
  Object.defineProperty(globalThis, "navigator", { configurable: true, value: { language } });
  try {
    const modal: React.ReactElement = (
      <LocaleProvider>
        <ApprovalModal approval={{ id: "synthetic", tool, subject }} onAnswer={() => assert.fail("render only")} />
      </LocaleProvider>
    );
    return renderToStaticMarkup(modal);
  } finally {
    if (saved) Object.defineProperty(globalThis, "navigator", saved);
    else Reflect.deleteProperty(globalThis, "navigator");
  }
}

const task = render("task", JSON.stringify({
  delegation: "task", access: "read", label: "Task-42 Inspect module", operations: ["read_file", "grep"],
  background: true, images: 2, max_steps: 6, prompt: "PRIVATE-instructions",
}));
for (const expected of ["Read operations only", "Task-42 Inspect module", "read_file, grep", "Background", "Images: 2", "Up to 6 steps"]) {
  assert.ok(task.includes(expected), expected);
}
const workflow = render("workflow", JSON.stringify({
  delegation: "workflow", access: "write", label: "batch-42", operations: ["read_file", "edit_file"],
  items: 3, steps: 2, resume: true, retries: 1, args: { content: "PRIVATE-body" },
}), "zh-CN");
for (const expected of ["含写入", "batch-42", "当前工作区", "3 项", "2 步", "恢复", "读取重试 1 次", "edit_file", "允许一次", "拒绝"]) {
  assert.ok(workflow.includes(expected), expected);
}
assert.doesNotMatch(workflow, /本会话允许|总是允许|PRIVATE|approval-raw/);

const inherited = render("task", '{"delegation":"task","inherited":true,"access":"read"}');
assert.match(inherited, /Inherits available tools/);
assert.match(inherited, /May write/);
const unknown = [
  render("task", ""),
  render("task", "PRIVATE-legacy"),
  render("task", JSON.stringify({ delegation: "task", access: "read", operations: ["PRIVATE-plugin"] })),
  render("workflow", JSON.stringify({ delegation: "task", access: "read", operations: ["ls"], label: "PRIVATE" })),
  render("workflow", "PRIVATE".repeat(200)),
];
for (const html of unknown) {
  assert.match(html, /May write/);
  assert.match(html, /Unverified scope/);
  assert.doesNotMatch(html, /Foreground|Read operations only/);
}
const conflicting = render("task", '{"delegation":"task","label":"sk-PRIVATE","access":"read","operations":["apply_patch"]}');
assert.doesNotMatch(conflicting, /Read operations only/);
for (const html of [task, inherited, conflicting, ...unknown]) {
  assert.match(html, /Allow once/);
  assert.match(html, /Deny/);
  assert.doesNotMatch(html, /PRIVATE|Allow for session|Always allow|approval-raw/);
}
const ordinary = render("read_file", "sample.txt");
assert.match(ordinary, /Allow for session/);
assert.match(ordinary, /Always allow/);
console.log("delegation-approval: ok");
