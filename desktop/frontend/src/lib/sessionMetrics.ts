import type { ContextInfo, ContextPanelInfo } from "./types";

const count = (n?: number) => Number.isSafeInteger(n) && n! > 0 ? n! : 0;

export function sessionMetrics(context: ContextInfo | undefined, panel?: ContextPanelInfo | null) {
  // The live snapshot and the file list arrive independently. Prefer a complete
  // generation, not per-counter maxima (rewind and clear can reduce totals).
  const source = context?.sessionStats ? context : panel?.sessionStats ? panel : context?.sessionPromptTokens !== undefined || context?.sessionCompletionTokens !== undefined ? context : panel;
  const stats = source?.sessionStats;
  const prompt = count(stats?.promptTokens ?? source?.sessionPromptTokens);
  const completion = count(stats?.completionTokens ?? source?.sessionCompletionTokens);
  const reported = count(stats?.totalTokens ?? (source && "usedTokens" in source ? source.totalTokens : context?.sessionTokens));
  const reasoning = Math.min(completion, count(stats?.reasoningTokens ?? source?.sessionReasoningTokens));
  const hasReasoning = reasoning > 0 || (stats?.reasoningTokensAvailable ?? source?.sessionReasoningTokensAvailable) === true;
  const partialReasoning = Boolean(stats?.reasoningTokensPartial ?? source?.sessionReasoningTokensPartial);
  const read = count(stats?.cacheHitTokens ?? source?.sessionCacheHitTokens);
  const miss = count(stats?.cacheMissTokens ?? source?.sessionCacheMissTokens);
  const cachedKnown = read + miss > 0 && read + miss <= prompt;
  const requests = count(stats?.requestCount ?? source?.requestCount);
  const total = reported || prompt + completion;
  const residual = Math.max(0, total - prompt - completion);
  const split = prompt + completion > 0 && prompt + completion <= total;
  const missing = stats?.missing ?? [];
  const historyGap = missing.some(key => ["historicalRequestIdentity", "historicalRequestBoundary", "requestCount"].includes(key));
  const coverageGap = historyGap || missing.includes("usage") || Boolean(stats && stats.usageRequestCount < requests);
  const incomplete = (field: "totalTokens" | "promptTokens" | "completionTokens" | "cacheHitTokens") =>
    missing.includes(field) || (requests > 0 && stats?.[`${field}Complete`] === false);
  const partial = coverageGap || incomplete("totalTokens") || incomplete("promptTokens") || incomplete("completionTokens")
    || (reported > 0 && prompt + completion > reported);
  const cacheComplete = cachedKnown && read + miss === prompt && !coverageGap && !incomplete("promptTokens") && !incomplete("cacheHitTokens");
  const known = (field: "totalTokens" | "promptTokens" | "completionTokens", n: number) =>
    n > 0 || Boolean(stats && requests && !coverageGap && !incomplete(field));
  return {
    stats, requests, split, partial, total, prompt, completion, reasoning, hasReasoning, partialReasoning,
    totalKnown: known("totalTokens", total),
    promptKnown: split && known("promptTokens", prompt),
    completionKnown: split && known("completionTokens", completion),
    historyGap,
    output: completion - reasoning, residual, cachedKnown, cacheComplete,
    cached: cachedKnown && (read > 0 || cacheComplete) ? read : undefined,
    uncached: cachedKnown && (miss > 0 || cacheComplete) ? miss : undefined,
    cachePercent: cacheComplete ? Math.round(read / prompt * 100) : undefined,
  };
}

export function occupancy(context?: ContextInfo, panel?: ContextPanelInfo | null) {
  const current = context?.contextUsedAvailable !== undefined ? context : panel?.contextUsedAvailable !== undefined ? panel : context ?? panel;
  const used = count(current && "usedTokens" in current ? current.usedTokens : current?.used);
  const window = count(context?.window) || count(panel?.windowTokens);
  const estimated = current?.contextUsedSource?.includes("estimate") === true;
  const available = estimated ? used > 0 : current?.contextUsedAvailable ?? (used > 0);
  const ratio = available && window ? used / window : undefined;
  const pct = ratio === undefined ? undefined : 100 * ratio;
  const label = pct === undefined ? "" : pct > 0 && pct < 0.1 ? "<0.1%" : (Math.round(pct * 10) / 10) + "%";
  const lastMeasured = current?.contextUsedSource === "historical_input_estimate";
  return { used, window, available, label, pct, estimated, lastMeasured, composition: current?.composition };
}

// Tracked receipts are a subset of a conversation after an upgrade or source
// change. Neither an empty result nor a successful balance lookup proves zero.
export function receiptCoverage(
  bill: { requests: number; settledRequests: number; allTrackedSettled: boolean; coverage?: string; error?: string } | undefined,
  requests: number, historyGap: boolean,
) {
  const settled = Boolean(bill?.settledRequests && bill.settledRequests > 0);
  const disputed = bill?.coverage === "identity_conflict" || bill?.coverage === "attribution_incomplete";
  const historic = Boolean(bill && (historyGap || requests !== bill.requests || bill.coverage === "unknown_history"));
  const complete = Boolean(bill && settled && !historic && !disputed && bill.allTrackedSettled &&
    (!bill.coverage || bill.coverage === "tracked_settled") && !bill.error && bill.requests === bill.settledRequests);
  return { settled, historic, complete, disputed };
}

// Wails transports CNY as a fixed six-decimal string. Sum before rounding.
function cnyMicros(value?: string) {
  const match = /^(-?)(\d{1,13})\.(\d{6})$/.exec(value ?? "");
  return match ? BigInt(match[1] + match[2] + match[3]) : undefined;
}

function displayMicros(amount: bigint, digits: 2 | 6) {
  const micros = amount < 0n ? -amount : amount;
  const units = digits === 2 ? (micros + 5000n) / 10000n : micros;
  if (micros > 0n && units === 0n) return amount < 0n ? ">-¥0.01" : "<¥0.01";
  const str = units.toString().padStart(digits + 1, "0");
  return (amount < 0n ? "-" : "") + "¥" + str.slice(0, -digits) + "." + str.slice(-digits);
}

export function formatCny(value?: string, digits: 2 | 6 = 2) {
  const amount = cnyMicros(value);
  return amount == null ? "-" : displayMicros(amount, digits);
}

export function combinedCny(cash?: string, gift?: string, digits: 2 | 6 = 2) {
  const a = cnyMicros(cash);
  const b = cnyMicros(gift);
  return a == null || b == null ? "-" : displayMicros(a + b, digits);
}
