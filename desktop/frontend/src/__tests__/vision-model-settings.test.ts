import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

const root = fileURLToPath(new URL("..", import.meta.url));
const panel = readFileSync(`${root}/components/SettingsPanel.tsx`, "utf8");
const bridge = readFileSync(`${root}/lib/bridge.ts`, "utf8");
const types = readFileSync(`${root}/lib/types.ts`, "utf8");
const en = readFileSync(`${root}/locales/en.ts`, "utf8");
const zh = readFileSync(`${root}/locales/zh.ts`, "utf8");

let passed = 0;
let failed = 0;
function check(value: boolean, label: string) {
  if (value) { process.stdout.write(`  PASS  ${label}\n`); passed += 1; }
  else { process.stdout.write(`  FAIL  ${label}\n`); failed += 1; }
}

console.log("\nvision model settings contract");
// Every chat model is treated as image-capable; a separate vision role no
// longer exists, so the settings surface must not offer or persist one.
check(!types.includes("visionModel"), "settings view has no vision model field");
check(!bridge.includes("SetVisionModel"), "bridge has no vision-only model setter");
check(!panel.includes("SetVisionModel"), "settings panel cannot set a vision model");
check(!panel.includes("effectiveVisionModel"), "settings panel has no effective vision model");
check(panel.includes("app.SetSubagentModel(ref)") && panel.includes("app.SetSubagentEffort(e.target.value)"), "general subagent controls remain separate");
check(["settings.visionModel", "settings.visionModelAuto", "settings.visionModelHint"].every((key) => !en.includes(`"${key}"`) && !zh.includes(`"${key}"`)), "vision model labels are gone from both locales");

console.log(`\n${passed} passed, ${failed} failed, ${passed + failed} total`);
if (failed > 0) process.exit(1);
