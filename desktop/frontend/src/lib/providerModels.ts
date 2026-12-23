import type { ProviderView } from "./types";

// Only the request carries the draft. Never derive a slot from a display
// name, and never keep a hidden discovery override after changing servers.
export function qaProviderCredentials(
  initial: Pick<ProviderView, "apiKeyEnv" | "keySet" | "baseUrl" | "modelsUrl"> | undefined,
  baseUrl: string, apiKeyEnv: string, keyDraft: string, keyless: boolean,
) {
  const key = keyDraft.trim();
  const env = apiKeyEnv.trim();
  const sameEndpoint = initial?.baseUrl === baseUrl.trim();
  const stored = sameEndpoint && initial?.keySet && initial.apiKeyEnv === env;
  return {
    apiKeyEnv: env,
    keySet: Boolean(key || stored),
    keyless: !key && (keyless || !env),
    modelsUrl: sameEndpoint ? initial?.modelsUrl ?? "" : "",
    qaDraft: { create: !initial, key },
  };
}

export function mergedFetchedProviderModels(current: string[], fetched: string[], options: { preserveCurated?: boolean } = {}): string[] {
  const saved = uniqueStrings(current);
  if (options.preserveCurated && saved.length > 0) return saved;
  return uniqueStrings([...saved, ...fetched]);
}

export function providerModelCandidates(current: string[], fetched: string[]): string[] {
  return uniqueStrings([...current, ...fetched]).filter(isLikelyChatModel);
}

export function providerDefaultModel(currentDefault: string, models: string[]): string {
  return currentDefault && models.includes(currentDefault) ? currentDefault : models[0] ?? "";
}

export function isLikelyChatModel(model: string): boolean {
  const lower = model.trim().toLowerCase();
  if (!lower) return false;
  for (const term of ["text-embedding", "text-to-speech", "speech-to-text"]) {
    if (lower.includes(term)) return false;
  }
  const nonChatTokens = new Set([
    "asr",
    "stt",
    "tts",
    "whisper",
    "embedding",
    "moderation",
    "rerank",
    "dall",
    "transcription",
  ]);
  return !lower.split(/[-_./:]+/).some((token) => nonChatTokens.has(token));
}

function uniqueStrings(values: string[]): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const value of values) {
    const model = value.trim();
    if (!model || seen.has(model)) continue;
    seen.add(model);
    out.push(model);
  }
  return out;
}
