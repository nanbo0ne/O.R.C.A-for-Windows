// node --import tsx --test src/__tests__/studio-jobs.test.ts
import assert from "node:assert/strict";
import { afterEach, test } from "node:test";
import { setImmediate as settle } from "node:timers/promises";
import {
  onStudioJobsChanged, readStudioBackgroundTimeout, saveStudioBackgroundTimeout,
  studioJobError, studioJobKey, studioJobRequest, StudioJobsIndex,
  type StudioJobSource, type StudioJobsBridge, type StudioJobView,
} from "../lib/studioJobs";

const previous = Object.getOwnPropertyDescriptor(globalThis, "window");
afterEach(() => {
  if (previous) Object.defineProperty(globalThis, "window", previous);
  else Reflect.deleteProperty(globalThis, "window");
});

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>(done => { resolve = done; });
  return { promise, resolve };
}

const running: StudioJobView = {
  id: "job:1", kind: "test", label: "Synthetic", status: "running", startedAt: 1000, finishedAt: 0,
  autoResume: true, truncated: false,
};
const done: StudioJobView = { ...running, status: "done", finishedAt: 2000, exitCode: 0 };
const a = { id: "a" }, b = { id: "b" };

function fixture(methods: Partial<StudioJobsBridge>) {
  const host = { go: { main: { App: methods } } };
  Object.defineProperty(globalThis, "window", { configurable: true, value: host });
  let sources: ReadonlyMap<string, StudioJobSource> = new Map();
  const index = new StudioJobsIndex(next => { sources = next; });
  return { index, read: (id: string) => sources.get(id), host };
}

test("only known events reach the source; newer reads win even after tab removal and reuse", async () => {
  const first = deferred<StudioJobView[]>(), late = deferred<StudioJobView[]>();
  const requests = [first.promise, Promise.resolve([done]), late.promise, Promise.resolve([running])];
  const ids: string[] = [];
  const { index, read, host } = fixture({
    async StudioJobsForTab(id) { ids.push(id); return requests.shift()!; },
  });
  let fire!: (event: unknown) => void;
  let closed = false;
  Object.assign(host, { runtime: { EventsOn(name: string, cb: typeof fire) {
    assert.equal(name, "studio:jobs-changed");
    fire = cb;
    return () => { closed = true; };
  } } });
  const off = onStudioJobsChanged(id => void index.refresh(id));
  index.setTabs([a, a, { id: "" }]);
  assert.equal(read(a.id)?.loading, true);
  for (const value of [null, {}, { tabId: 1 }, { tabId: "" }, { tabId: "gone" }, { tabId: a.id }]) fire(value);
  await settle();
  assert.equal(read(a.id)?.jobs[0], done);
  first.resolve([running]);
  await settle();
  assert.equal(read(a.id)?.jobs[0], done);
  fire({ tabId: a.id });
  index.setTabs([]);
  assert.equal(read(a.id), undefined);
  index.setTabs([a]);
  late.resolve([done]);
  await settle();
  assert.equal(read(a.id)?.jobs[0], running);
  assert.deepEqual(ids, ["a", "a", "a", "a"]);
  off?.();
  assert.ok(closed);
});

test("actions use the source and the current snapshot; batch opt-out does not stop the process", async () => {
  const calls: string[][] = [];
  const ack = deferred<void>();
  const { index, read } = fixture({
    async StudioJobsForTab(id) { return id === a.id ? [running] : [done]; },
    async StopStudioJob(...args) { calls.push(["stop", ...args]); return ack.promise; },
    async DisableStudioJobResume(...args) { calls.push(["disable", ...args]); },
  });
  index.setTabs([a, b]);
  await settle();
  assert.notEqual(studioJobKey(a.id, running), studioJobKey(b.id, running));
  assert.notEqual(studioJobKey(a.id, running), studioJobKey(a.id, { ...running, startedAt: 2000 }));
  await index.act(a.id, { ...running }, "stop");
  await index.act(b.id, done, "stop");
  const stop = index.act(a.id, running, "stop");
  await index.act(a.id, running, "disable");
  await index.act(b.id, done, "disable");
  assert.equal(read(a.id)?.action?.kind, "stop");
  index.setTabs([b]);
  index.setTabs([a, b]);
  await settle();
  const next = read(a.id);
  ack.resolve();
  await stop;
  assert.equal(read(a.id), next);
  assert.deepEqual(calls, [["stop", "a", "job:1"], ["disable", "b", "job:1"]]);
});

test("a failing source is isolated; stale mutations reconcile without retrying", async () => {
  let count = 0;
  const { index, read } = fixture({
    async StudioJobsForTab(id) {
      if (id === b.id) throw new Error("deadline exceeded");
      return count ? [] : [running];
    },
    async StopStudioJob() { count++; throw "background job is unavailable or already finished"; },
  });
  index.setTabs([a, b]);
  await settle();
  assert.equal(read(b.id)?.error, "timeout");
  assert.equal(read(a.id)?.jobs.length, 1);
  await index.act(a.id, running, "stop");
  assert.equal(count, 1);
  assert.equal(read(a.id)?.actionError, "unavailable");
  assert.deepEqual(read(a.id)?.jobs, []);
  assert.equal(studioJobError("background job conversation unavailable"), "unavailable");
  assert.equal(studioJobError("synthetic internal detail"), "failed");
});

test("the UI deadline ends a hung read without issuing another request", async t => {
  fixture({});
  t.mock.timers.enable();
  let calls = 0;
  const request = studioJobRequest(() => { calls++; return new Promise<never>(() => {}); });
  t.mock.timers.tick(15001);
  await assert.rejects(request, error => studioJobError(error) === "timeout");
  assert.equal(calls, 1);
});

test("the browser mock remembers seconds independently of jobs and rejects invalid writes", async () => {
  const { app } = await import("../lib/bridge");
  assert.equal(await app.StudioBackgroundTimeout(), 7200);
  for (const limit of [1, 900, 1800, 3600, 7200, 14400, 28800, 86400, 3661]) {
    await app.SetStudioBackgroundTimeout(limit);
    assert.equal(await app.StudioBackgroundTimeout(), limit);
  }
  for (const invalid of [0, -1, 1.5, 86401, NaN, Infinity]) {
    await assert.rejects(app.SetStudioBackgroundTimeout(invalid));
    assert.equal(await app.StudioBackgroundTimeout(), 3661);
  }
});

test("invalid reads cannot turn into a default, and failed writes leave the old value intact", async () => {
  const calls: number[] = [];
  let stored = 0;
  fixture({
    async StudioBackgroundTimeout() { return stored; },
    async SetStudioBackgroundTimeout(value) { calls.push(value); throw new Error("fixture only"); },
  });
  const read = () => readStudioBackgroundTimeout(new AbortController().signal);
  for (const invalid of [0, -12, 86401, 3.5, NaN, Infinity]) {
    stored = invalid;
    await assert.rejects(read());
    await assert.rejects(saveStudioBackgroundTimeout(invalid));
  }
  assert.deepEqual(calls, []);
  stored = 12345;
  assert.equal(await read(), stored);
  await assert.rejects(saveStudioBackgroundTimeout(900));
  assert.equal(await read(), stored);
  assert.deepEqual(calls, [900]);
});

test("reopening waits for the actual write even past the UI deadline; closed dialogs skip queued reads", async t => {
  t.mock.timers.enable();
  const ack = deferred<void>();
  let stored = 7200;
  const calls: string[] = [];
  fixture({
    async StudioBackgroundTimeout() { calls.push("read"); return stored; },
    async SetStudioBackgroundTimeout(value) { calls.push("write"); await ack.promise; stored = value; },
  });
  const saving = saveStudioBackgroundTimeout(1800);
  t.mock.timers.tick(15001);
  await assert.rejects(saving, error => studioJobError(error) === "timeout");
  await assert.rejects(saveStudioBackgroundTimeout(900));
  const closed = new AbortController();
  const cancelled = readStudioBackgroundTimeout(closed.signal);
  closed.abort();
  const reopened = readStudioBackgroundTimeout(new AbortController().signal);
  await settle();
  assert.deepEqual(calls, ["write"]);
  ack.resolve();
  await assert.rejects(cancelled, { name: "AbortError" });
  assert.equal(await reopened, 1800);
  assert.deepEqual(calls, ["write", "read"]);
});
