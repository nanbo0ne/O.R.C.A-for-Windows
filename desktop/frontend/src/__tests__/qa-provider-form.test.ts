import { strict as assert } from "node:assert";
import { qaProviderCredentials } from "../lib/providerModels";

const base = "http://127.0.0.1:12345/v1";
const saved = { baseUrl: base, modelsUrl: base + "/models", apiKeyEnv: "SHARED_KEY", keySet: true };
const first = qaProviderCredentials(undefined, base, "", " synthetic ", false);
assert.equal(first.apiKeyEnv, ""); // backend allocates a private slot on save
assert.equal(first.keyless, false);
assert.deepEqual(first.qaDraft, { create: true, key: "synthetic" });
assert.deepEqual(qaProviderCredentials(undefined, base, "", " synthetic ", false), first);
assert.equal(qaProviderCredentials(undefined, base, "", "", false).keyless, true);
assert.equal(qaProviderCredentials(undefined, base, "SHARED_KEY", "", false).keyless, false);
assert.equal(qaProviderCredentials(saved, base, "SHARED_KEY", "", true).keyless, true);
const edit = qaProviderCredentials(saved, base, saved.apiKeyEnv, "", false);
assert.equal(edit.keySet, true);
assert.equal(edit.keyless, false);
assert.equal(edit.modelsUrl, saved.modelsUrl);
assert.deepEqual(edit.qaDraft, { create: false, key: "" });
const changed = qaProviderCredentials(saved, "http://127.0.0.1:12346", saved.apiKeyEnv, "", false);
assert.equal(changed.modelsUrl, "");
assert.equal(changed.keySet, false);
assert.equal(qaProviderCredentials(saved, base, "OTHER", "", false).keySet, false);
