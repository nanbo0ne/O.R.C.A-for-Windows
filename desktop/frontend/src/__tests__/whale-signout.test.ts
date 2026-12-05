import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { resetWhaleCatalogSync, syncWhaleCatalog } from "../lib/whaleCatalogSync";

let notices = 0;
const resolves: Array<(value: unknown) => void> = [];
Object.assign(globalThis, { window: {
  dispatchEvent: () => { notices++; },
  go: { main: { App: { WhaleStackRefreshModels: () => new Promise((resolve) => resolves.push(resolve)) } } },
} });
const first = syncWhaleCatalog();
resetWhaleCatalogSync();
const second = syncWhaleCatalog();
resolves[0]({});
await first;
assert.equal(notices, 0, "old catalog completion must not notify after signout");
assert.equal(syncWhaleCatalog(), second, "old cleanup must not reset the new pending refresh");
resolves[1]({});
await second;
assert.equal(notices, 1);

const root = new URL("../", import.meta.url);
const component = readFileSync(new URL("components/AccountCapsule.tsx", root), "utf8");
for (const key of ["account.signOut", "account.signOutHint", "account.signOutBusy", "account.signOutShared"]) {
  for (const locale of ["en", "zh"]) assert.ok(readFileSync(new URL(`locales/${locale}.ts`, root), "utf8").includes(`"${key}"`));
}
assert.ok(component.includes("WhaleStackSignOut(cutoff)"));
assert.ok(component.includes('t("account.refreshModels")') && component.includes('t("account.openSettings")'));
console.log("whale-signout: catalog generation, locales and retained menu actions passed");
