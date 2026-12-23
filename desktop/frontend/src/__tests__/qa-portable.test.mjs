import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const source = (file) => readFileSync(new URL("../components/" + file, import.meta.url), "utf8");
const settings = source("SettingsPanel.tsx");
const models = settings.slice(settings.indexOf("function ModelsSection("), settings.indexOf("function ProvidersSection("));
const keySave = settings.slice(settings.indexOf("const saveKeyEnvAndAutoRefresh ="), settings.indexOf("const saveProviderKey ="));

assert.match(models, /if \(s\.portableQA \|\| subtab !== "usage"\) return;[\s\S]*?app\.FetchProviderModels\(provider\)/);
assert.match(keySave, /await app\.SetProviderKey\(apiKeyEnv, value\);\s*if \(s\.portableQA\) return;\s*try \{\s*const fetched = await app\.FetchProviderModels/);
assert.match(settings, /setAdding\(s\.portableQA \? "custom" : "official"\)/);
assert.match(settings, /customOnly=\{s\.portableQA\}/);
assert.match(settings, /if \(!customOnly && mode === "official"\)/);
assert.match(settings, /onClick=\{\(\) => void fetchModels\(\)\}/);
assert.match(settings, /!s\.portableQA && <SettingsField label=\{t\("settings\.autoCheckUpdates"\)/);
assert.match(source("AccountCapsule.tsx"), /if \(status\.disabled\) return null;/);
