import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const source = (file) => readFileSync(new URL("../components/" + file, import.meta.url), "utf8");
const settings = source("SettingsPanel.tsx");
const models = settings.slice(settings.indexOf("function ModelsSection("), settings.indexOf("function ProvidersSection("));
const editor = settings.slice(settings.indexOf("function ProviderEditor("), settings.indexOf("function KeyField("));

assert.doesNotMatch(models, /app\.FetchProviderModels\(/);
assert.doesNotMatch(settings, /app\.SetProviderKey\(|apiKeyEnvFromProviderName/);
assert.match(editor, /portableQA \? qaProviderCredentials\(/);
assert.match(editor, /studioDraft: \{ create: !initial, key \}/);
assert.match(editor, /const fetchModels = async [\s\S]*?await app\.FetchProviderModels\(/);
assert.match(settings, /setAdding\(s\.portableQA \? "custom" : "official"\)/);
assert.match(settings, /customOnly=\{s\.portableQA\}/);
assert.match(settings, /if \(!customOnly && mode === "official"\)/);
assert.match(settings, /onClick=\{\(\) => void fetchModels\(\)\}/);
assert.match(settings, /!s\.portableQA && <SettingsField label=\{t\("settings\.autoCheckUpdates"\)/);
assert.match(source("AccountCapsule.tsx"), /if \(status\.disabled\) return null;/);
