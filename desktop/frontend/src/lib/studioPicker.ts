import type { Locale, Translator } from "./i18n";
import { modelDisplayLabel, selectableModels } from "./modelCatalog";
import type { ModelInfo } from "./types";

export const pickerText = {
  zh: {
    account: "账号模型", provider: "API 来源", signIn: "账号登录",
    search: "搜索模型或来源", clear: "清空搜索", noMatch: "没有匹配的模型",
    connect: "接入 API", manage: "管理模型", settings: "账号与接入设置",
    readFailed: "无法读取模型列表", pickFailed: "切换模型失败",
    refreshModels: "刷新鲸栈在线模型", refreshEffort: "刷新在线强度目录",
    refreshFailed: "在线刷新失败", effortFailed: "更改思考强度失败",
  },
  en: {
    account: "Account models", provider: "API providers", signIn: "Sign in",
    search: "Search models or sources", clear: "Clear search", noMatch: "No matching models",
    connect: "Connect API", manage: "Manage models", settings: "Account and provider settings",
    readFailed: "Could not load models", pickFailed: "Could not switch model",
    refreshModels: "Refresh WhaleStack models online", refreshEffort: "Refresh effort levels online",
    refreshFailed: "Online refresh failed", effortFailed: "Could not change reasoning effort",
  },
} satisfies Record<Locale, Record<string, string>>;

type Source = "account" | "provider";
export const pickerSources: Source[] = ["account", "provider"];

export function modelSource(model: ModelInfo): Source {
  if (model.provider === "鲸栈" || model.provider.startsWith("orca-account-") ||
      model.metadataSource === "orca-account-server") return "account";
  return "provider";
}

function providerLabel(model: ModelInfo, t: Translator): string {
  switch (model.provider) {
    case "deepseek":
    case "deepseek-flash":
    case "deepseek-pro":
      return model.metadataSource === "deepseek_official" ? t("settings.providerLabel.deepseek") : model.provider;
    case "mimo-api":
    case "mimo":
    case "xiaomi-mimo":
      return t("settings.providerLabel.mimoApi");
    case "mimo-token-plan":
    case "mimo-pro":
    case "mimo-flash":
      return t("settings.providerLabel.mimoTokenPlan");
    default:
      return model.provider;
  }
}

export function pickerRows(models: ModelInfo[], locale: Locale, t: Translator) {
  const seen = new Set<string>();
  const duplicates = new Set<string>();
  const rows = selectableModels(models).map(model => {
    const source = modelSource(model);
    const name = model.displayName?.trim() || modelDisplayLabel(model.ref, model.model, model.metadataSource === "deepseek_official");
    const provider = providerLabel(model, t);
    const key = JSON.stringify([name, provider]).toLowerCase();
    if (seen.has(key)) duplicates.add(key);
    seen.add(key);
    const search = [name, model.ref, provider, pickerText[locale][source]].join(" ").toLowerCase();
    return { model, name, provider, source, search, key };
  });
  // Resolve collisions before filtering so the same row keeps its subtitle
  // even when the search hides its sibling.
  return rows.map(({ key, ...row }) => ({
    ...row, subtitle: duplicates.has(key) ? row.model.ref : row.provider,
  }));
}

export function filterPickerRows(rows: ReturnType<typeof pickerRows>, query: string) {
  const words = query.trim().toLowerCase().split(/\s+/);
  return pickerSources.map(source => ({
    source,
    rows: rows.filter(row => row.source === source && words.every(word => row.search.includes(word))),
  })).filter(group => group.rows.length > 0);
}
