import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import ts from "typescript";
import { en } from "../locales/en";
import { zh } from "../locales/zh";

// As in the clipboard tests, run only the real callbacks with a synthetic
// bridge. No application bootstrap, profile, history files or native runtime.
function callbacks(file: string, names: string[]) {
  const source = ts.createSourceFile(file, readFileSync(new URL(file, import.meta.url), "utf8"), ts.ScriptTarget.Latest, true);
  const declarations: string[] = [];
  function visit(node: ts.Node) {
    if (ts.isVariableDeclaration(node) && names.includes(node.name.getText(source))) {
      declarations.push(`const ${node.getText(source)};`);
    }
    ts.forEachChild(node, visit);
  }
  visit(source);
  assert.equal(declarations.length, names.length);
  return ts.transpileModule(declarations.join("\n"), { compilerOptions: { target: ts.ScriptTarget.ES2022 } }).outputText;
}
const controller = callbacks("../lib/useController.ts", ["bumpSessionLoadSeq", "sessionLoadCurrent", "resumeSession"]);
const drawer = callbacks("../App.tsx", ["historyResumePending", "onResumeSession"]);
const row = { scope: "project", workspaceRoot: "synthetic", topicId: "topic", path: "B.jsonl" };
const first = [{ content: "branch A" }];
const second = [{ content: "branch B" }];

function fixture() {
  const tab = { id: "target", scope: row.scope, topicId: row.topicId, readOnly: false, running: false };
  const activeRef = { current: { id: tab.id } };
  const state = { running: false, meta: { modelUnavailable: false }, items: first };
  const calls: string[][] = [];
  const notices: string[] = [];
  const actions: string[] = [];
  const original = { kind: "history" };
  let view: typeof original | null = original;
  const seq = new Map([[tab.id, 1]]);
  const mock = {
    load: async () => second,
    wait: async () => {},
    unavailable: true,
  };
  const bindings = {
    state, activeRef, activeTabId: "previous", histView: original, retired: { current: new Set() },
    statesRef: { current: new Map([[tab.id, state]]) }, sessionLoadSeq: { current: seq },
    useCallback: (fn: unknown) => fn, useRef: (current: unknown) => ({ current }),
    t: (key: string) => key, showToast: (key: string) => notices.push(key),
    workspaceDisplayName: () => "workspace", refreshTabMetas: async () => [],
    openProjectTab: async () => tab, openGlobalTab: async () => tab,
    waitForTabReady: () => mock.wait(), refreshCheckpoints: async () => {}, refreshContextForTab: async () => {},
    setHistView: (update: (v: typeof view) => typeof view) => { view = update(view); },
    dispatchTo: (id: string, action: { type: string; messages: typeof second; meta: typeof state.meta }) => {
      assert.equal(id, tab.id);
      actions.push(action.type);
      if (action.type === "reset") state.items = [];
      if (action.type === "history") state.items = action.messages;
      if (action.type === "meta") state.meta = action.meta;
    },
    app: {
      ResumeSessionForTab: async (id: string, path: string) => { calls.push([id, path]); return mock.load(); },
      MetaForTab: async () => ({ modelUnavailable: mock.unavailable }),
    },
  };
  const api = new Function(...Object.keys(bindings), controller + drawer + "\nreturn { onResumeSession, sessionLoadCurrent };")(...Object.values(bindings));
  return {
    tab, activeRef, mock, state, calls, actions, notices, original, get view() { return view; },
    select: (session = row): Promise<void> => api.onResumeSession(session),
    olderLoadIsCurrent: (): boolean => api.sessionLoadCurrent(tab.id, 1),
  };
}

test("failed B keeps the drawer and A intact; retry selects B read-only", async () => {
  const x = fixture();
  x.mock.load = async () => { throw new Error("synthetic bridge error"); };
  await x.select();
  assert.equal(x.view, x.original);
  assert.deepEqual(x.actions, []);
  assert.deepEqual(x.notices, ["history.failedResumeBranch"]);
  assert.equal(x.state.items, first);
  assert.ok(x.olderLoadIsCurrent());
  x.mock.load = async () => second;
  await x.select();
  assert.deepEqual(x.calls, [["target", row.path], ["target", row.path]]);
  assert.equal(x.view, null);
  assert.equal(x.state.items, second);
  assert.equal(x.state.meta.modelUnavailable, true);
  assert.equal(x.notices[x.notices.length - 1], "history.openedBranchReadOnly");
  assert.equal(x.olderLoadIsCurrent(), false);
});

test("a successful empty branch replaces A instead of leaving a stale transcript", async () => {
  const x = fixture();
  x.tab.scope = "global";
  x.mock.unavailable = false;
  x.mock.load = async () => [];
  await x.select({ ...row, scope: "global", workspaceRoot: "" });
  assert.deepEqual(x.state.items, []);
  assert.equal(x.view, null);
  assert.deepEqual(x.notices, []);
});

test("wrong topic, read-only target and a tab switch during startup do not submit", async () => {
  const x = fixture();
  await x.select({ ...row, topicId: "foreign" });
  x.tab.readOnly = true;
  await x.select();
  x.tab.readOnly = false;
  x.mock.wait = async () => { x.activeRef.current = { id: "other" }; };
  await x.select();
  assert.deepEqual(x.calls, []);
  assert.deepEqual(x.actions, []);
  assert.equal(x.view, x.original);
  assert.deepEqual(x.notices, Array(3).fill("history.failedResumeBranch"));
});

test("a pending selection neither closes early nor accepts a second branch", async () => {
  const x = fixture();
  let release!: () => void;
  const pending = new Promise<void>(resolve => { release = resolve; });
  x.mock.load = async () => { await pending; return second; };
  const opening = x.select();
  await x.select({ ...row, path: "C.jsonl" });
  assert.equal(x.view, x.original);
  assert.deepEqual(x.notices, ["history.branchPending"]);
  release();
  await opening;
  assert.deepEqual(x.calls, [["target", row.path]]);
  assert.equal(x.state.items, second);
});

test("both locales distinguish failed, read-only and pending branch states", () => {
  for (const dict of [en, zh]) {
    const labels = [dict["history.failedResumeBranch"], dict["history.openedBranchReadOnly"], dict["history.branchPending"]];
    assert.ok(labels.every(label => label.trim().length > 0));
    assert.equal(new Set(labels).size, 3);
  }
});
