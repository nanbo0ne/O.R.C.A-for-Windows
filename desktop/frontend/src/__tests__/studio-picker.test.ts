import assert from "node:assert/strict";
import { test } from "node:test";
import { t } from "../lib/i18n";
import { filterPickerRows, modelSource, pickerRows } from "../lib/studioPicker";
import type { ModelInfo } from "../lib/types";

function model(provider: string, id = "shared", displayName = "Choice"): ModelInfo {
  return { provider, model: id, displayName, ref: `${provider}/${id}`, current: false };
}

test("API gateways do not become account models due to their provider ID or address", () => {
  for (const name of ["orca-local", "local", "local-2", "local-1234", "local-11434-3"]) {
    assert.equal(modelSource(model(name)), "provider");
  }
  for (const name of ["not-local", "local-cloud", "local-1234-other", "remote"]) {
    assert.equal(modelSource(model(name, "orca-local")), "provider");
  }
  assert.equal(modelSource(model("鲸栈", "lens-main")), "account");
  assert.equal(modelSource(model("orca-account-1")), "account");
});

test("grouping preserves the original ref, API source order, and selection across sources", () => {
  const models = [model("external"), model("local-2"), model("鲸栈"), model("orca-local")];
  models[2].current = true;
  const rows = pickerRows(models, "zh", t);
  const groups = filterPickerRows(rows, " ");
  assert.deepEqual(groups.map(g => g.source), ["account", "provider"]);
  assert.deepEqual(groups[1].rows.map(r => r.model.ref), ["external/shared", "local-2/shared", "orca-local/shared"]);
  assert.equal(rows.find(r => r.model.current)?.model.ref, "鲸栈/shared");
  assert.equal(new Set(rows.map(r => r.subtitle)).size, 4);
  assert.deepEqual(filterPickerRows(rows, "API  CHOICE").map(g => g.source), ["provider"]);
  assert.deepEqual(filterPickerRows(rows, "absent"), []);
  assert.deepEqual(filterPickerRows([], ""), []);
});

test("search includes long IDs and keeps subtitles stable for same-provider collisions", () => {
  const longId = "abcd/".repeat(45) + "v2";
  const rows = pickerRows([model("local", "v1"), model("local", longId)], "en", t);
  const [result] = filterPickerRows(rows, "  Local   /V2 cHoIcE  ");
  assert.equal(result.rows.length, 1);
  assert.equal(result.rows[0].subtitle, "local/" + longId);
  assert.equal(rows[0].subtitle, "local/v1");
});

test("official alias deduplication never merges a custom provider into it", () => {
  const alias = { ...model("deepseek", "deepseek-v4-flash", ""), current: true, metadataSource: "deepseek_official" };
  const canonical = { ...model("deepseek", "deepseek-flash", ""), metadataSource: "deepseek_official" };
  const rows = pickerRows([alias, canonical, model("local", "deepseek-v4-flash", "")], "en", t);
  assert.equal(rows.length, 2);
  assert.equal(rows[0].model.ref, canonical.ref);
  assert.equal(rows[0].model.current, true);
  assert.equal(rows[0].name, "DeepSeek V4.1 Flash");
  assert.equal(rows[1].model.ref, "local/deepseek-v4-flash");
  assert.equal(rows[1].name, "deepseek-v4-flash");
});
