package hosttools

// The drivers are constant command-line arguments. User code and vars arrive
// only via stdin. Neither namespace is a sandbox: both tools require approval
// as host code execution, including when a process is reused.
const pythonDriver = `
import asyncio, functools, inspect, json, os, subprocess, sys, threading, traceback, types, weakref

workspace = sys.argv.pop()
requests = sys.stdin
sys.stdin = sys.__stdin__ = open(os.devnull)
stdout, stderr = sys.stdout, sys.stderr
main = sys.modules["__main__"] = types.ModuleType("__main__")
scope = main.__dict__
scope.update(vars={}, json=json, sys=sys)

# Keep the original classes (including isinstance and subclass behavior).
# Track children that may have inherited one of the driver's descriptors.
writers = []
max_writers = 256
popen_init = subprocess.Popen.__init__
popen_args = inspect.signature(popen_init)
@functools.wraps(popen_init)
def track_child(self, *args, **kwargs):
    options = popen_args.bind(self, *args, **kwargs).arguments
    popen_init(self, *args, **kwargs)
    for name in ("stdout", "stderr"):
        target = options.get(name)
        if target is None or target in (1, 2, stdout, stderr, stdout.buffer, stderr.buffer):
            if len(writers) == max_writers:
                writers[:] = [child for child in writers if child.poll() is None]
            if len(writers) <= max_writers:
                writers.append(self)
            break
subprocess.Popen.__init__ = track_child

# An event loop can resume callbacks even without a live thread. Do not
# keep loops alive ourselves; asyncio.run closes its loop before returning.
loops = weakref.WeakSet()
loop_init = asyncio.BaseEventLoop.__init__
@functools.wraps(loop_init)
def track_loop(self, *args, **kwargs):
    loop_init(self, *args, **kwargs)
    loops.add(self)
asyncio.BaseEventLoop.__init__ = track_loop

def unfinished():
    return (threading.active_count() > 1 or len(sys._current_frames()) > 1
            or any(not loop.is_closed() for loop in loops)
            or len(writers) > max_writers or any(child.poll() is None for child in writers))

for line in requests:
    request = json.loads(line)
    status = 0
    try:
        os.chdir(workspace)
        if "vars" in request:
            scope.setdefault("vars", {}).update(request["vars"])
        exec(compile(request["code"], "<repl>", "exec"), scope)
    except Exception:
        status = 1
        traceback.print_exc(file=stderr)
    finally:
        sys.stdout, sys.stderr = stdout, stderr
    # A still-running thread can write to either native descriptor, not
    # just to sys.stdout. Never share that process with the next request.
    if unfinished():
        status |= 2
    writers.clear()
    marker = request["fence"] + str(status)
    for stream in (stderr, stdout):
        stream.write(marker)
        stream.flush()
`

const nodeDriver = `
(async () => {
  const vm = require("node:vm");
  const lines = require("node:readline").createInterface({input: process.stdin, crlfDelay: Infinity});
  const stdout = process.stdout.write.bind(process.stdout);
  const stderr = process.stderr.write.bind(process.stderr);
  const {AsyncLocalStorage, createHook} = require("node:async_hooks");
  const submission = new AsyncLocalStorage();
  // Some Node versions keep synchronous random jobs alive until GC. Only
  // distinguish them if this runtime exposes a callback marker on an actual
  // async job. Unknown implementations retain the conservative reset.
  function randomJobPrototype() {
    let sample;
    const probe = createHook({init(id, type, parent, resource) {
      if (type === "RANDOMBYTESREQUEST") sample = resource;
    }}).enable();
    try {
      require("node:crypto").randomBytes(1, () => {});
      if (typeof WeakRef === "function" && typeof sample?.ondone === "function")
        return Object.getPrototypeOf(sample);
    } catch {
      // Crypto is optional in some builds.
    } finally {
      probe.disable();
    }
  }
  const randomJob = randomJobPrototype();
  const pending = new Map();
  let overflow = false;
  const forget = id => pending.delete(id);
  // Track descendants of submitted code only, including unref'ed timers.
  // The driver's own stdin, promises and output fences must not count.
  createHook({
    init(id, type, parent, resource) {
      if (!submission.getStore()) return;
      if (pending.size >= 8192) {
        overflow = true;
        return;
      }
      // A strong reference would retain user buffers and delay destroy.
      const inspect = randomJob && type === "RANDOMBYTESREQUEST" && resource;
      pending.set(id, inspect ? new WeakRef(resource) : null);
    },
    destroy: forget,
    promiseResolve: forget
  }).enable();
  globalThis.vars = {};
  const createRequire = require("node:module").createRequire;
  const path = require("node:path");
  const workspace = process.argv.pop();
  globalThis.require = createRequire(path.join(workspace, "repl.cjs"));
  for await (const line of lines) {
    const request = JSON.parse(line);
    let status = 0;
    // Await inside the context: assimilating a returned thenable can itself
    // start work after runInThisContext has returned.
    await submission.run(true, async () => {
      try {
        process.chdir(workspace);
        if (request.vars) {
          Object.defineProperties(globalThis.vars, Object.getOwnPropertyDescriptors(request.vars));
        }
        await vm.runInThisContext(request.code, {
          filename: "<repl>",
          importModuleDynamically: vm.constants?.USE_MAIN_CONTEXT_DEFAULT_LOADER
        });
      } catch (err) {
        status = 1;
        stderr(String(err?.stack || err) + "\n");
      }
    });
    // Flush ordinary writes and let Node deliver deferred destroy hooks
    // for awaited timers and I/O. Never wait for abandoned work to finish.
    if (pending.size) {
      await Promise.all([new Promise(r => stdout("", r)), new Promise(r => stderr("", r))]);
      await new Promise(setImmediate);
      // The callback is installed after init, so check only after the turn.
      for (const [id, ref] of pending) {
        const job = ref?.deref();
        if (job && Object.getPrototypeOf(job) === randomJob && !("ondone" in job)) forget(id);
      }
    }
    if (overflow || pending.size) status |= 2;
    const marker = request.fence + status;
    stderr(marker);
    stdout(marker);
  }
})().catch(() => process.exit(1));
`
