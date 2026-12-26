// tsx --test src/__tests__/studio-background.test.ts
import assert from "node:assert/strict";
import test from "node:test";
import { initialState, reducer, type Item } from "../lib/useController";
import type { WireEvent } from "../lib/types";

type State = typeof initialState;
function emit(state: State, e: WireEvent) {
  return reducer(state, { type: "event", e: { tabId: "fixture", ...e } });
}
const stats = (s: State) => s.items.filter((item): item is Extract<Item, { kind: "turn_stats" }> => item.kind === "turn_stats");
const start = (s: State, turnId: string) => emit(s, { kind: "turn_started", turnId });
const send = (s: State) => reducer(s, { type: "user", text: "Synthetic question", seq: s.seq });
const handoff = (s: State, turnId: string) => emit(s, { kind: "turn_done", turnId, outcome: "background", turnTokens: 35 });

test("a handoff releases the composer, not a failure, cancellation or final answer", () => {
  let s = start(send(initialState), "first");
  s = emit(s, { kind: "text", turnId: "first", messageId: "progress", text: "Starting" });
  s = emit(s, {
    kind: "turn_done", turnId: "first", outcome: "background", err: "waiting for background jobs",
    turnTokens: 13, turnCost: 0.02, turnCostAvailable: true, turnCurrency: "$",
  });
  assert.deepEqual([s.running, s.turnActive, s.cancelRequested, s.cancelSlow], [false, false, false, false]);
  assert.deepEqual([s.currentTurnId, s.live, s.pendingUser, s.currentAssistant], [undefined, undefined, undefined, undefined]);
  assert.deepEqual(s.items.map(item => item.kind), ["user", "assistant", "turn_stats"]);
  assert.equal(s.items.some(item => item.final || (item.kind === "assistant" && item.streaming)), false);
  const [receipt] = stats(s);
  assert.deepEqual([receipt.outcome, receipt.success, receipt.liveHandoff, receipt.tokens, receipt.cost],
    ["background", false, true, 13, 0.02]);
  assert.equal(send(s).running, true);
});

test("status can release first; authoritative totals reconcile without a second row or a stale restart", () => {
  let s = start(send(initialState), "first");
  s = reducer(s, { type: "turn_status", turnEpoch: s.turnEpoch, status: { running: false, outcome: "background", turnId: "first" } });
  assert.equal(s.running, false);
  assert.equal(stats(s)[0].outcome, "background");
  s = handoff(s, "first");
  assert.deepEqual(stats(s).map(item => item.tokens), [35]);
  assert.equal(start(s, "first"), s);
  assert.equal(reducer(s, { type: "turn_status", status: { turnId: "first", running: true } }), s);
  const pending = send(s);
  assert.equal(handoff(pending, "first").pendingUser, "Synthetic question");
});

test("a resumed stream owns a fresh epoch; older deltas, cancellation and completion cannot claim it", () => {
  const old = handoff(start(send(initialState), "a"), "a");
  let s = start(old, "b");
  assert.equal(s.turnEpoch, old.turnEpoch + 1);
  assert.equal(start(s, "b").turnEpoch, s.turnEpoch);
  s = emit(s, { kind: "reasoning", turnId: "b", messageId: "new", itemId: "r", reasoning: "Plan" });
  s = emit(s, { kind: "text", turnId: "b", messageId: "new", itemId: "m", text: "First" });
  s = emit(s, { kind: "text", turnId: "a", messageId: "old", text: "stale" });
  s = emit(s, { kind: "message", turnId: "a", messageId: "old", text: "stale" });
  s = reducer(s, { type: "turn_status", turnEpoch: old.turnEpoch, status: { running: false, outcome: "cancelled" } });
  s = emit(s, { kind: "turn_done", turnId: "a", outcome: "background", turnTokens: 54 });
  assert.deepEqual([s.running, s.currentTurnId, s.live?.text, s.live?.reasoning], [true, "b", "First", "Plan"]);
  s = emit(s, { kind: "message", turnId: "b", messageId: "new", itemId: "m", text: "Final" });
  s = emit(s, { kind: "answer_committed", turnId: "b", finalMessageId: "new", finalItemId: "m" });
  s = emit(s, { kind: "turn_done", turnId: "b", outcome: "success", turnTokens: 21 });
  assert.equal(s.items.filter(item => item.kind === "user").length, 1);
  assert.deepEqual(s.items.filter(item => item.final).map(item => item.messageId), ["new"]);
  assert.deepEqual(stats(s).map(item => [item.turnId, item.outcome, item.tokens]), [["a", "background", 54], ["b", "success", 21]]);
});

test("history remains inert, and a later resume cannot claim a legacy user or borrow an earlier final", () => {
  const replay = reducer(initialState, { type: "history", messages: [
    { role: "user", content: "Unidentified legacy question" },
    { role: "assistant", content: "Earlier answer", turnId: "previous", final: true },
    { role: "user", content: "Run example", turnId: "one" },
    { role: "turn_stats", content: "", turnId: "one", outcome: "background" },
  ] });
  assert.equal(replay.running, false);
  assert.equal(stats(replay)[0].liveHandoff, undefined);
  const twice = handoff(start(replay, "two"), "two");
  const result = emit(start(twice, "three"), { kind: "turn_done", turnId: "three", outcome: "success" });
  assert.deepEqual(result.items.filter(item => item.kind === "user").map(item => item.turnId), [undefined, "one"]);
  assert.deepEqual(stats(result).map(item => item.outcome), ["background", "background", "interrupted"]);
});
