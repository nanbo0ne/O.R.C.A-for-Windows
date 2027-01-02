import type { Translator } from "./i18n";

// A rejected model response says nothing about actions already taken on the page.
export function browserTaskError(t: Translator, error?: string): string | undefined {
  if (!error) return;
  const reason = /\bbrowser response rejected:\s*([\w-]+)\b/i.exec(error)?.[1].toLowerCase();
  switch (reason) {
    case "output_limit": return t("browser.outputLimit");
    case "content_filter": return t("browser.responseFiltered");
    case "repetition_truncation": return t("browser.responseRepeated");
    case "abnormal_finish": return t("browser.responseInterrupted");
  }
  if (/\bbrowser completion is not confirmed by fresh evidence:/i.test(error)) {
    return t("browser.resultUnconfirmed");
  }
}

export function browserTaskLabel(t: Translator, state?: string) {
  switch (state) {
    case "running": return t("browser.working");
    case "awaiting_approval": return t("browser.awaitingApproval");
    case "awaiting_upload": return t("browser.awaitingUpload");
    case "stopping": return t("composer.stopping");
    default: return t("browser.aiRunning", { state: state ?? "" });
  }
}
