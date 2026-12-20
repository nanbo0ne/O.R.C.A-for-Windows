// Run after Wails bindings are generated: tsx src/__tests__/tool-library-settings.test.ts
import assert from "node:assert/strict";
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { config } from "../../wailsjs/go/models";
import { ToolLibraryPanel, syncToolLibrarySettings } from "../components/ToolLibraryPanel";
import { LocaleProvider } from "../lib/i18n";
import type { ToolLibrarySettings } from "../lib/types";
import { en } from "../locales/en";
import { zh } from "../locales/zh";

function settings(mask: number): ToolLibrarySettings {
  return {
    threadManagementEnabled: !!(mask & 1),
    webSearchEnabled: !!(mask & 2),
    replRuntimeEnabled: !!(mask & 4),
    documentToolsEnabled: !!(mask & 8),
    hostSystemToolsEnabled: !!(mask & 16),
    conversationSearchEnabled: !!(mask & 32),
    proactiveToolUseEnabled: !!(mask & 64),
  };
}

const initial = renderToStaticMarkup(createElement(LocaleProvider, null,
  createElement(ToolLibraryPanel, { onClose: () => undefined })));
assert.match(initial, /aria-busy="true"/);
assert.doesNotMatch(initial, /aria-pressed="true"/, "never show all-on defaults while loading");
for (const messages of [en, zh]) {
  assert.match(messages["toolLibrary.effectHint"], /tools\.enabled/);
  assert.match(messages["toolLibrary.effectHint"], /Assistant.*Orca.*bash/);
}

// Use the production bridge proxy and the generated class. Only the Wails
// endpoint is synthetic; no browser, profile or real configuration is used.
let current: unknown;
let override: ToolLibrarySettings | undefined;
let failRead = false;
let failWrite = false;
let reads = 0;
const writes: Partial<ToolLibrarySettings>[] = [];
const endpoint = {
  async GetToolLibrarySettings() {
    reads++;
    if (failRead) throw new Error("synthetic read failure");
    return current;
  },
  async SetToolLibrarySettings() {
    throw new Error("workspace snapshot must not be written as global preferences");
  },
  async PatchToolLibrarySettings(value: Partial<ToolLibrarySettings>) {
    if (failWrite) throw new Error("synthetic write failure");
    const wire = JSON.stringify(value);
    writes.push(JSON.parse(wire));
    current = config.ToolLibraryConfig.createFrom(override ?? { ...(current as ToolLibrarySettings), ...JSON.parse(wire) });
  },
};
const previous = Object.getOwnPropertyDescriptor(globalThis, "window");
Object.defineProperty(globalThis, "window", { configurable: true, value: { go: { main: { App: endpoint } } } });
try {
  for (let mask = 0; mask < 128; mask++) {
    const expected = settings(mask);
    const model: ToolLibrarySettings = config.ToolLibraryConfig.createFrom(JSON.stringify(expected));
    assert.deepEqual({ ...model }, expected, "binding must use the exact JSON keys, including false");
    current = model;
    const loaded = await syncToolLibrarySettings();
    assert.deepEqual(loaded.settings, expected);
    assert.ok(loaded.settings);
    const draft = { ...loaded.settings, hostSystemToolsEnabled: !expected.hostSystemToolsEnabled };
    const before = reads;
    const after = await syncToolLibrarySettings(draft, loaded.settings);
    assert.equal(reads, before + 1, "successful writes must be read back");
    assert.deepEqual(writes[writes.length - 1], { hostSystemToolsEnabled: draft.hostSystemToolsEnabled });
    assert.deepEqual(after.settings, draft);
    assert.equal(after.matches, true);
  }

  current = {
    ThreadManagementEnabled: true, WebSearchEnabled: false, REPLRuntimeEnabled: true,
    DocumentToolsEnabled: false, HostSystemToolsEnabled: true,
    ConversationSearchEnabled: false, ProactiveToolUseEnabled: false,
  };
  assert.deepEqual((await syncToolLibrarySettings()).settings, settings(21));
  const mixed = { ...settings(1), HostSystemToolsEnabled: true, REPLRuntimeEnabled: true, extra: true };
  current = mixed;
  assert.deepEqual((await syncToolLibrarySettings()).settings, settings(1));
  await syncToolLibrarySettings(mixed, settings(0));
  assert.deepEqual(writes[writes.length - 1], { threadManagementEnabled: true }, "stale aliases must never go back to Go");

  const initialCount = writes.length;
  await syncToolLibrarySettings(settings(1), settings(1));
  assert.equal((await syncToolLibrarySettings(settings(127))).settings, null, "no edits without a loaded baseline");
  assert.equal(writes.length, initialCount, "an unchanged draft must not write");
  const original = settings(127);
  current = { ...original, conversationSearchEnabled: false };
  const changed = await syncToolLibrarySettings({ ...original, webSearchEnabled: false, replRuntimeEnabled: false }, original);
  assert.deepEqual(writes[writes.length - 1], { webSearchEnabled: false, replRuntimeEnabled: false });
  assert.equal(changed.matches, true, "another editor's independent change is not a workspace conflict");
  assert.equal(changed.settings?.conversationSearchEnabled, false, "keep concurrent changes on readback");

  const oldEndpoint = endpoint.PatchToolLibrarySettings;
  Reflect.deleteProperty(endpoint, "PatchToolLibrarySettings");
  const unsupported = await syncToolLibrarySettings(settings(0), settings(1));
  assert.equal(unsupported.matches, false, "a real legacy host must fail closed, not write every key");
  endpoint.PatchToolLibrarySettings = oldEndpoint;

  override = settings(0);
  const overridden = await syncToolLibrarySettings(settings(127), settings(0));
  assert.equal(overridden.matches, false);
  assert.deepEqual(overridden.settings, override);
  override = undefined;
  failRead = true;
  const unverified = await syncToolLibrarySettings(settings(0), settings(1));
  assert.equal(unverified.settings, null);
  assert.equal(unverified.matches, false);
  assert.match(unverified.error, /synthetic read failure/);
  failRead = false;
  failWrite = true;
  await assert.rejects(syncToolLibrarySettings(settings(127), settings(0)), /synthetic write failure/);
  const count = writes.length;
  for (current of [null, {}, { ...settings(127), hostSystemToolsEnabled: "false" }]) {
    assert.equal((await syncToolLibrarySettings()).settings, null);
  }
  assert.equal(writes.length, count, "invalid reads must not persist defaults");
} finally {
  if (previous) Object.defineProperty(globalThis, "window", previous);
  else Reflect.deleteProperty(globalThis, "window");
}
console.log("tool-library-settings: 128 binding round trips, legacy fields, overrides and errors passed");
