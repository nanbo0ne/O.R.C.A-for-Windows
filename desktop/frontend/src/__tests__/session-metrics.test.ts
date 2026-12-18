import assert from "node:assert/strict";
import { sessionMetrics, occupancy, receiptCoverage, formatCny, combinedCny } from "../lib/sessionMetrics";
import type { ContextInfo, ContextPanelInfo, SessionStats } from "../lib/types";

const stats: SessionStats = {
  promptTokens: 180000, cacheHitTokens: 152000, cacheMissTokens: 28000,
  completionTokens: 9000, reasoningTokens: 3120, reasoningTokensAvailable: true,
  reasoningTokensPartial: false, totalTokens: 189000,
  requestCount: 14, usageRequestCount: 14, turnCount: 3, toolCount: 11,
  modelDurationMs: 50000, toolDurationMs: 3000, averageTTFTMs: 211, outputTPS: 165,
  ttftSampleCount: 14, outputTPSSampleCount: 14, modelDurationSampleCount: 14, missing: [],
};
const ctx: ContextInfo = {
  used: 15474, window: 1048576, contextUsedAvailable: true, sessionTokens: 189000,
  sessionStats: stats, promptTokens: 15357, completionTokens: 117, totalTokens: 15474,
};
const stale = { sessionStats: { ...stats, totalTokens: 320000 }, contextUsedAvailable: true, usedTokens: 80000 } as ContextPanelInfo;
const m = sessionMetrics(ctx, stale);
assert.equal(m.total, 189000);
assert.equal(m.prompt + m.output + m.reasoning, m.total);
assert.equal(m.output, 5880);
assert.equal(m.cachePercent, 84);
assert.equal(m.uncached, 28000);
assert.equal(m.partial, false);
assert.equal(occupancy(ctx, stale).label, "1.5%");
assert.equal(occupancy({ ...ctx, used: 0, contextUsedAvailable: false }, stale).label, "");
assert.equal(occupancy({ ...ctx, used: 0 }, stale).label, "0%");
assert.equal(occupancy({ ...ctx, used: 9 }).label, "<0.1%");
const resumed = occupancy({ ...ctx, contextUsedAvailable: false, contextUsedSource: "historical_last_request_estimate" });
assert.equal(resumed.estimated, true);
assert.equal(resumed.used, 15474);
assert.equal(resumed.available, true);
const partial = sessionMetrics({ ...ctx, sessionStats: {
  ...stats, usageRequestCount: 13, cacheMissTokens: 0, reasoningTokensPartial: true,
} });
assert.equal(partial.partial, true);
assert.equal(partial.partialReasoning, true);
assert.equal(partial.cachePercent, undefined);
assert.equal(sessionMetrics({ ...ctx, sessionStats: { ...stats, cacheMissTokens: 0, cacheHitTokens: 0 } }).cached, undefined);
assert.equal(sessionMetrics({ ...ctx, sessionStats: { ...stats, totalTokens: 189123 } }).residual, 123);
assert.equal(sessionMetrics({ ...ctx, sessionStats: { ...stats, totalTokens: 100 } }).split, false);
const missing = sessionMetrics({ ...ctx, sessionStats: {
  ...stats, requestCount: 1, usageRequestCount: 1, promptTokens: 0, completionTokens: 0, totalTokens: 0,
  reasoningTokens: 0, cacheHitTokens: 0, cacheMissTokens: 0, missing: ["totalTokens", "promptTokens", "completionTokens"]
} });
assert.equal(missing.partial, true);
assert.equal(missing.totalKnown, false);
assert.equal(missing.promptKnown, false);
assert.equal(missing.completionKnown, false);
const promptOnly = sessionMetrics({...ctx,sessionStats:{...stats,totalTokens:100, promptTokens:100,completionTokens:0,
  reasoningTokens:0, missing:["totalTokens","completionTokens"]}});
assert.equal(promptOnly.partial, true);
assert.equal(promptOnly.promptKnown, true);
assert.equal(promptOnly.completionKnown, false);
const partialHistory = sessionMetrics({...ctx,sessionStats:{...stats,missing:["historicalRequestBoundary","requestCount"]}});
assert.equal(partialHistory.historyGap, true);
const explicitMiss = sessionMetrics({ ...ctx, sessionStats: { ...stats, cacheHitTokens: 0, cacheMissTokens: stats.promptTokens, cacheHitTokensComplete: true } });
assert.equal(explicitMiss.cachePercent, 0);
assert.equal(explicitMiss.cached, 0);
const mixedReports = sessionMetrics({ ...ctx, sessionStats: { ...stats, cacheHitTokensComplete: false, completionTokensComplete: false } });
assert.equal(mixedReports.partial, true);
assert.equal(mixedReports.cachePercent, undefined);
assert.equal(occupancy({ ...ctx, contextUsedSource: "historical_input_estimate", contextUsedAvailable: false }).lastMeasured, true);
assert.equal(partialHistory.cachePercent, undefined);
const receipt = {requests: 4, settledRequests: 4, allTrackedSettled: true};
assert.equal(receiptCoverage(receipt,4,false).complete,true);
assert.equal(receiptCoverage(receipt,4,true).complete,false);
assert.equal(receiptCoverage({...receipt,allTrackedSettled:false},4,false).complete,false);
assert.equal(receiptCoverage({...receipt,error:"whalestack_receipt_attribution_unknown"},4,false).complete,false);
assert.equal(receiptCoverage({requests:0,settledRequests:0,allTrackedSettled:false},0,false).complete,false);
for (const coverage of ["unknown_history", "identity_conflict", "attribution_incomplete", "tracked_partial"]) {
  const result = receiptCoverage({ ...receipt, coverage }, 4, false);
  assert.equal(result.complete, false);
  assert.equal(result.disputed, ["identity_conflict", "attribution_incomplete"].includes(coverage));
}
assert.equal(receiptCoverage({ ...receipt, coverage: "tracked_settled" }, 4, false).complete, true);
assert.equal(formatCny(), "-");
assert.equal(formatCny("0.000000"), "¥0.00");
assert.equal(formatCny("0.000017"), "<¥0.01");
assert.equal(formatCny("0.000017", 6), "¥0.000017");
assert.equal(formatCny("9007199254740.995000"), "¥9007199254741.00");
assert.equal(formatCny("2.675000"), "¥2.68");
assert.equal(formatCny("2.674999"), "¥2.67");
assert.equal(formatCny("-12.345000"), "-¥12.35");
assert.equal(formatCny("1e8"), "-");
assert.equal(combinedCny("0.000000", "0.451190"), "¥0.45");
assert.equal(combinedCny("0.112422", "0.338768", 6), "¥0.451190");
assert.equal(combinedCny("0.005001", "0.005001"), "¥0.01");
assert.equal(combinedCny("0.000000", "0.000001"), "<¥0.01");
assert.equal(combinedCny("-1.000000", "0.999999"), ">-¥0.01");
assert.equal(combinedCny("9007199254740.999999", "0.000002", 6), "¥9007199254741.000001");
assert.equal(combinedCny("1.000000", undefined), "-");
assert.equal(combinedCny("invalid", "1.000000"), "-");
console.log("session metrics passed");
