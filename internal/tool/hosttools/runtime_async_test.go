package hosttools

import (
	"strings"
	"testing"
)

// The second submission releases the first one's writer. This exercises a
// real overlap even when process startup or the Go scheduler is slow.
func TestRuntimeDelayedOutput(t *testing.T) {
	for _, sample := range runtimeSamples {
		t.Run(sample.language, func(t *testing.T) {
			_, item := runtimeFixture(t, sample)
			start := `import threading, sys
release = threading.Event()
def late():
    if release.wait(5):
        print("previous-out")
        print("previous-err", file=sys.stderr)
worker = threading.Thread(target=late, daemon=True)
worker.start()
print("first")`
			next := `if "release" in globals():
    release.set()
    worker.join(2)
print("second")`
			if sample.language == "node" {
				start = `let release = false;
const worker = setInterval(() => {
  if (release) {
    clearInterval(worker);
    console.log("previous-out");
    console.error("previous-err");
  }
}, 5);
worker.unref();
console.log("first")`
				next = `if (typeof release !== "undefined") release = true;
new Promise(r => setTimeout(() => { console.log("second"); r() }, 100))`
			}
			got, err := submit(t.Context(), item, replInput{Code: start})
			if err != nil || !strings.HasPrefix(got, "first\n[interpreter reset:") {
				t.Fatalf("start: %q, %v", got, err)
			}
			checkREPL(t, t.Context(), item, replInput{Code: next}, "second")
		})
	}
}

func TestRuntimePendingOnError(t *testing.T) {
	for _, sample := range runtimeSamples {
		t.Run(sample.language, func(t *testing.T) {
			_, item := runtimeFixture(t, sample)
			start := `import threading
items = []
timer = threading.Timer(30, lambda: print("late"))
timer.start()
print("before")`
			if sample.language == "node" {
				start = `const items = [];
setTimeout(() => process.exit(17), 30000);
console.log("before");`
			}
			got, err := submit(t.Context(), item, replInput{Code: start + "\n" + sample.fail})
			if got != "before" || err == nil || !strings.Contains(err.Error(), "synthetic-error") ||
				!strings.Contains(err.Error(), "interpreter reset") {
				t.Fatalf("lost exception or reset: %q, %v", got, err)
			}
			checkREPL(t, t.Context(), item, replInput{Code: sample.fresh}, "1")
		})
	}
}

func TestRuntimeNodeSyncRandomDoesNotReset(t *testing.T) {
	_, item := runtimeFixture(t, runtimeSamples[1])
	code := `const c = require("node:crypto");
const items = [c.randomUUID(), c.randomBytes(8)];
console.log(items.length)`
	checkREPL(t, t.Context(), item, replInput{Code: code}, "2")
	checkREPL(t, t.Context(), item, replInput{Code: "console.log(items[0].length, items[1].length)"}, "36 8")
}

func TestRuntimeNodeLateCallback(t *testing.T) {
	m, item := runtimeFixture(t, runtimeSamples[1])
	for _, tc := range []struct{ name, start string }{
		{"timer", `setTimeout(()=>console.log(11111),250); console.log(10001);`},
		{"random_callback", `require("node:crypto").randomBytes(8, () => {
  setTimeout(() => console.error(11111), 250).unref();
});
console.log(10001);`},
		{"thenable", `({then(resolve) {
  setTimeout(() => console.error(11111), 250);
  console.log(10001);
  resolve();
}})`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkREPL(t, t.Context(), item, replInput{Code: "console.log(0)"}, "0")
			old := m.slots[interpreterKey{"", "node"}].process
			got, err := submit(t.Context(), item, replInput{Code: tc.start})
			if err != nil || !strings.HasPrefix(got, "10001\n[interpreter reset:") || !old.exited() {
				t.Fatalf("writer not retired before return: %q, %v", got, err)
			}
			next := `new Promise(r=>setTimeout(()=>{console.log(22222);r()},600))`
			checkREPL(t, t.Context(), item, replInput{Code: next}, "22222")
		})
	}
}

func TestRuntimeJoinedWorkAndSplitUTF8(t *testing.T) {
	for _, sample := range runtimeSamples {
		t.Run(sample.language, func(t *testing.T) {
			_, item := runtimeFixture(t, sample)
			joined := `import threading
items = []
def write_parts():
    items.append(7)
    for stream in (sys.stdout, sys.stderr):
        for b in "\u4e2d\u6587\U00020000".encode():
            stream.buffer.write(bytes([b]))
worker = threading.Thread(target=write_parts)
worker.start()
worker.join()`
			use := "print(items[0])"
			if sample.language == "node" {
				joined = `const items = [];
new Promise(resolve => setTimeout(() => {
  items.push(7);
  for (const stream of [process.stdout, process.stderr]) {
    for (const b of Buffer.from("\u4e2d\u6587\u{20000}")) stream.write(Buffer.from([b]));
  }
  resolve();
}, 10))`
				use = "console.log(items[0])"
			}
			const word = "\u4e2d\u6587\U00020000"
			checkREPL(t, t.Context(), item, replInput{Code: joined}, word+"\nstderr:\n"+word)
			got, err := submit(t.Context(), item, replInput{Code: sample.fail})
			if got != "" || err == nil || !strings.Contains(err.Error(), "synthetic-error") ||
				strings.Contains(err.Error(), "interpreter reset") {
				t.Fatalf("ordinary exception: %q, %v", got, err)
			}
			checkREPL(t, t.Context(), item, replInput{Code: use}, "7")
		})
	}
}

func TestRuntimePythonDeferredWriters(t *testing.T) {
	const child = `import subprocess, sys
flags = getattr(subprocess, "CREATE_NO_WINDOW", 0)
def start(code):
    return subprocess.Popen([sys.executable, "-I", "-B", "-u", "-c", code],
        stdin=subprocess.DEVNULL, creationflags=flags)
`
	for _, tc := range []struct {
		name, start, next string
	}{
		{"inherited_output", child + `child = start("import time; time.sleep(30); print('late')")`, "child"},
		{"scheduled_callback", `import asyncio
loop = asyncio.new_event_loop()
loop.call_soon(print, "previous")`, "loop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, item := runtimeFixture(t, runtimeSamples[0])
			got, err := submit(t.Context(), item, replInput{Code: tc.start})
			if err != nil || !strings.Contains(got, "interpreter reset") {
				t.Fatalf("retained deferred writer: %q, %v", got, err)
			}
			checkREPL(t, t.Context(), item, replInput{Code: "print('" + tc.next + "' in globals())"}, "False")
		})
	}
	t.Run("completed", func(t *testing.T) {
		_, item := runtimeFixture(t, runtimeSamples[0])
		code := child + `import asyncio
value = start("print(123)").wait()
asyncio.run(asyncio.sleep(0))`
		checkREPL(t, t.Context(), item, replInput{Code: code}, "123")
		checkREPL(t, t.Context(), item, replInput{Code: "print(value)"}, "0")
	})
}
