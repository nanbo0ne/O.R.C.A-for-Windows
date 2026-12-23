import assert from "node:assert/strict";
import { t } from "../lib/i18n";
import type { TabMeta } from "../lib/types";
import { initialState, reducer, requestTabClose } from "../lib/useController";

const owner = { id: "owner" } as TabMeta;
const next = { id: "next" } as TabMeta;
const privateError = new Error(String.raw`save failed: C:\synthetic\private\draft.jsonl`);
const rejected = (ListTabs: () => Promise<TabMeta[]>) => requestTabClose(owner.id, {
  CloseTab: async () => { throw privateError; },
  ListTabs,
});

const before = reducer(initialState, { type: "user", text: "synthetic message", seq: 0 });
for (const list of [
  async () => [owner, next],
  async () => [],
  async () => { throw privateError; },
  () => { throw privateError; },
]) {
  const warning = await rejected(list);
  assert.deepEqual(warning, { type: "local_notice", level: "warn", text: t("tabBar.closeFailed") });
  const after = reducer(before, warning);
  assert.deepEqual(after.items.slice(0, -1), before.items);
  assert.equal(after.running, before.running);
  assert.equal(after.sessionEpoch, before.sessionEpoch);
}
assert.deepEqual(await rejected(async () => [owner]), {
  type: "local_notice", level: "warn", text: t("tabBar.closeLast"),
});
assert.equal(await rejected(async () => [next]), undefined);
assert.equal(await requestTabClose(owner.id, {
  CloseTab: async (id) => assert.equal(id, owner.id),
  ListTabs: async () => assert.fail("successful close should not need verification"),
}), undefined);
