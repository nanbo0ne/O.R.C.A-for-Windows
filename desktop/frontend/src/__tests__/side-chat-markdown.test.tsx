import assert from "node:assert/strict";
import { register } from "node:module";
import React from "react";
import { renderToReadableStream, renderToStaticMarkup } from "react-dom/server";
import { LocaleProvider } from "../lib/i18n";
import type { SideChatMessage } from "../lib/types";

// Render just the panel. Neither Wails nor the browser mock should be contacted.
register("data:text/javascript," + encodeURIComponent(`
  export function load(url, context, next) {
    if (url.endsWith(".css")) return { format: "module", source: "", shortCircuit: true };
    if (url.endsWith("/lib/bridge.ts")) return {
      format: "module", shortCircuit: true,
      source: "export const app = null; export function openExternal() { throw Error('unexpected external link'); }"
    };
    return next(url, context);
  }
`));
const { SideChatMessages, SideChatPanel } = await import("../components/SideChatPanel");

function render(children: React.ReactElement) {
  return renderToStaticMarkup(<LocaleProvider>{children}</LocaleProvider>);
}

function bubble(content: string, role: SideChatMessage["role"] = "assistant") {
  const message = { id: "synthetic", role, content, createdAt: 1 };
  return render(<SideChatMessages messages={[message]} busy={false} />);
}

const prose = "**bold** and `inline`\n\n- one\n- two\n\n1. first\n2. second";
const reply = bubble(prose);
assert.match(reply, /side-chat__msg--assistant/);
assert.match(reply, /<strong>bold<\/strong>/);
assert.match(reply, /<code class="md-code">inline<\/code>/);
assert.match(reply, /<ul>\s*<li>one<\/li>\s*<li>two<\/li>/);
assert.match(reply, /<ol>\s*<li>first<\/li>/);
assert.doesNotMatch(reply, /\*\*bold\*\*|`inline`/);
const question = bubble(prose, "user");
assert.match(question, /side-chat__msg--user/);
assert.ok(question.includes(prose));
assert.doesNotMatch(question, /class="md"|<strong>|<ul>/);

const line = "x".repeat(2048);
assert.ok(bubble("`" + line + "`").includes('<code class="md-code">' + line + "</code>"));
for (const suffix of ["", "\n```"]) {
  const code = bubble("```ts\n" + line + suffix);
  assert.match(code, /class="code-block"/);
  assert.match(code, /code-block__copy/);
  assert.ok(code.includes(line));
  assert.doesNotMatch(code, /```/);
}

// Static rendering can stop at CodeViewer's Suspense fallback. Also check the
// lazy highlighter with code that must remain inert after highlighting.
const snippet: SideChatMessage = {
  id: "code", role: "assistant", createdAt: 2,
  content: "```ts\nconst html = '<script>" + line + "</script>';\n```",
};
const stream = await renderToReadableStream(
  <LocaleProvider><SideChatMessages messages={[snippet]} busy={false} /></LocaleProvider>,
);
await stream.allReady;
const highlighted = await new Response(stream).text();
assert.match(highlighted, /class="code hljs" data-lang="ts"/);
assert.ok(highlighted.includes(line));
assert.doesNotMatch(highlighted, /<script|code--loading/i);

const table = bubble("| key | value |\n| --- | --- |\n| a | " + line + " |");
assert.match(table, /<table>/);
assert.ok(table.includes(line));
assert.match(bubble("$$\nx^2\n$$"), /katex-display/);
const unsafe = bubble("<script>bad()</script>\n\n[unsafe](javascript:bad)\n\n**safe**");
assert.doesNotMatch(unsafe, /<script|<a\b|javascript:/i);
assert.match(unsafe, /<strong>safe<\/strong>/);

const idle = render(<SideChatPanel />);
assert.match(idle, /side-chat__empty/);
assert.match(idle, /<textarea[^>]*disabled/);
assert.match(idle, /side-chat__send"[^>]*disabled/);
const waiting = render(<SideChatMessages messages={[]} busy />);
assert.match(waiting, /side-chat__bubble--loading/);
assert.doesNotMatch(waiting, /side-chat__empty|class="md"/);
console.log("side-chat-markdown: ok");
