import type { Translator } from "./i18n";

export function browserTaskLabel(t: Translator, state?: string) {
  switch (state) {
    case "running": return t("browser.working");
    case "awaiting_approval": return t("browser.awaitingApproval");
    case "awaiting_upload": return t("browser.awaitingUpload");
    case "stopping": return t("composer.stopping");
    default: return t("browser.aiRunning", { state: state ?? "" });
  }
}
