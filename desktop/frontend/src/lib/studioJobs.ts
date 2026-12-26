export interface StudioJobView {
  id: string;
  kind: string;
  label: string;
  status: "running" | "done" | "failed" | "timed_out" | "killed";
  startedAt: number;
  finishedAt: number;
  exitCode?: number;
  autoResume: boolean;
  truncated: boolean;
}

export interface StudioJobPreview {
  status: StudioJobView["status"];
  output: string;
  truncated: boolean;
}

export interface StudioJobsBridge {
  StudioBackgroundTimeout(): Promise<number>;
  SetStudioBackgroundTimeout(seconds: number): Promise<void>;
  StudioJobsForTab(tabId: string): Promise<StudioJobView[]>;
  StudioJobOutput(tabId: string, jobId: string): Promise<StudioJobPreview>;
  StopStudioJob(tabId: string, jobId: string): Promise<void>;
  DisableStudioJobResume(tabId: string, jobId: string): Promise<void>;
}

interface StudioJobsWindow {
  go?: { main?: { App?: StudioJobsBridge } };
  runtime?: { EventsOn(name: string, callback: (payload: unknown) => void): () => void };
}

// Wails can inject the bindings after module evaluation.
function host(): StudioJobsWindow | undefined {
  return typeof window === "undefined" ? undefined : window as unknown as StudioJobsWindow;
}

export function onStudioJobsChanged(refresh: (tabId: string) => void) {
  const runtime = host()?.runtime;
  return runtime?.EventsOn?.("studio:jobs-changed", payload => {
    const tabId = (payload as { tabId?: unknown } | null)?.tabId;
    if (typeof tabId === "string" && tabId.trim()) refresh(tabId);
  });
}

export type StudioJobError = "unavailable" | "timeout" | "failed";

export function studioJobError(error: unknown): StudioJobError {
  const message = error instanceof Error ? error.message : typeof error === "string" ? error : "";
  if (/background job (conversation unavailable|is unavailable or already finished)/i.test(message)) return "unavailable";
  if (/deadline exceeded|timed?\s*out/i.test(message)) return "timeout";
  return "failed";
}

// A deadline bounds the UI wait, never retries a mutation or kills the job.
export async function studioJobRequest<T>(invoke: (app: StudioJobsBridge) => Promise<T>): Promise<T> {
  const app = host()?.go?.main?.App ?? (import.meta.env?.DEV ? (await import("./bridge")).app : undefined);
  if (!app) throw new Error("Studio jobs bridge unavailable");
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    return await Promise.race([
      invoke(app),
      new Promise<never>((_, reject) => {
        timer = setTimeout(() => reject(new Error("timeout")), 15000);
      }),
    ]);
  } finally {
    clearTimeout(timer);
  }
}

export function validBackgroundTimeout(seconds: number) {
  return Number.isInteger(seconds) && seconds >= 1 && seconds <= 86400;
}

// A dialog may close while Wails is still saving. Keep the actual write as
// the barrier, not the lifetime of the dialog or its UI request deadline.
let timeoutWrite: Promise<void> | undefined;

export function readStudioBackgroundTimeout(signal: AbortSignal) {
  return studioJobRequest(async app => {
    await timeoutWrite?.catch(() => {});
    signal.throwIfAborted();
    const seconds = await app.StudioBackgroundTimeout();
    if (!validBackgroundTimeout(seconds)) throw new Error("Invalid background command time limit");
    return seconds;
  });
}

export function saveStudioBackgroundTimeout(seconds: number) {
  return studioJobRequest(async app => {
    if (timeoutWrite || !validBackgroundTimeout(seconds)) throw new Error("Invalid or pending background command time limit");
    try {
      timeoutWrite = app.SetStudioBackgroundTimeout(seconds);
      await timeoutWrite;
    } finally {
      timeoutWrite = undefined;
    }
  });
}

export type StudioJobAction = "stop" | "disable";
export interface StudioJobSource {
  jobs: StudioJobView[];
  loading: boolean;
  error?: StudioJobError;
  action?: { jobId: string; kind: StudioJobAction };
  actionError?: StudioJobError;
}

export function studioJobKey(tabId: string, job: StudioJobView): string {
  return JSON.stringify([tabId, job.id, job.startedAt]);
}

// Keep the navigation count live even with the dialog closed. Requests belong
// to a source, never the currently active conversation or a bare job ID.
export class StudioJobsIndex {
  private sources = new Map<string, StudioJobSource>();
  private reads = new Map<string, symbol>();

  constructor(private publish: (sources: ReadonlyMap<string, StudioJobSource>) => void) {}

  setTabs(tabs: { id: string }[]) {
    const ids = new Set(tabs.map(tab => tab.id).filter(id => id.trim()));
    let removed = false;
    for (const id of this.sources.keys()) {
      if (ids.has(id)) continue;
      this.sources.delete(id);
      this.reads.delete(id);
      removed = true;
    }
    if (removed) this.publish(new Map(this.sources));
    for (const id of ids) {
      if (this.sources.has(id)) continue;
      this.sources.set(id, { jobs: [], loading: true });
      void this.refresh(id);
    }
  }

  clear() {
    this.sources.clear();
    this.reads.clear();
  }

  private update(tabId: string, changes: Partial<StudioJobSource>) {
    const current = this.sources.get(tabId);
    if (!current) return;
    this.sources.set(tabId, { ...current, ...changes });
    this.publish(new Map(this.sources));
  }

  refreshAll() {
    for (const id of this.sources.keys()) void this.refresh(id, true);
  }

  async refresh(tabId: string, dismissError = false) {
    if (!this.sources.has(tabId)) return;
    const request = Symbol();
    this.reads.set(tabId, request);
    this.update(tabId, { loading: true, error: undefined, ...(dismissError && { actionError: undefined }) });
    try {
      const jobs = await studioJobRequest(app => app.StudioJobsForTab(tabId));
      if (!Array.isArray(jobs)) throw new Error("Invalid job list");
      if (this.reads.get(tabId) === request) this.update(tabId, { jobs, loading: false });
    } catch (error) {
      if (this.reads.get(tabId) === request) {
        this.update(tabId, { jobs: [], loading: false, error: studioJobError(error) });
      }
    }
  }

  async act(tabId: string, job: StudioJobView, kind: StudioJobAction) {
    const source = this.sources.get(tabId);
    if (!source || source.loading || source.action || !source.jobs.includes(job)) return;
    if (kind === "stop" ? job.status !== "running" : !job.autoResume) return;
    // Auto-resume is shared by the batch, so serialize actions per source.
    const action = { jobId: job.id, kind };
    this.update(tabId, { action, actionError: undefined });
    let actionError: StudioJobError | undefined;
    try {
      await studioJobRequest(app => kind === "stop"
        ? app.StopStudioJob(tabId, job.id)
        : app.DisableStudioJobResume(tabId, job.id));
    } catch (error) {
      actionError = studioJobError(error);
    }
    if (this.sources.get(tabId)?.action !== action) return;
    this.update(tabId, { action: undefined, actionError });
    await this.refresh(tabId);
  }
}
