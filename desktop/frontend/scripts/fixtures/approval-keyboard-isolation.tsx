import { useLayoutEffect, useRef, useState } from "react";
import { createRoot } from "react-dom/client";
import { ApprovalModal } from "../../src/components/ApprovalModal";
import { AnchoredPopover } from "../../src/components/AnchoredPopover";
import { Composer } from "../../src/components/Composer";
import { SettingsPanel } from "../../src/components/SettingsPanel";
import { LocaleProvider } from "../../src/lib/i18n";
import { app } from "../../src/lib/bridge";
import "../../src/styles.css";
import "../../src/workspace.css";

// Standalone Vite fixture only: never mount in a desktop shell.
if (window.go || window.runtime) throw new Error("Browser mock required");
const capabilities = await app.GetProductCapabilities();
const noop = () => {};
const root = createRoot(document.getElementById("root")!);
const calls: string[] = [];
let next = 0;
let arrive = noop;
let openPopover = noop;

function Scene({ tool, running }: { tool: string; running: boolean }) {
  const [settings, showSettings] = useState(false);
  const [pending, setPending] = useState(tool);
  const [popover, showPopover] = useState(false);
  const anchor = useRef<HTMLButtonElement>(null);
  useLayoutEffect(() => {
    arrive = () => setPending("read_file");
    openPopover = () => showPopover(true);
    return () => { arrive = openPopover = noop; };
  }, []);
  return <LocaleProvider>
    <main data-scene={next}>
      <button id="open" ref={anchor} onClick={() => showSettings(true)}>Open</button>
      <button id="outside">Other action</button>
      <input id="editing" />
      {pending && <ApprovalModal
        approval={{ id: "synthetic-" + next, tool: pending, subject: "sample.txt" }}
        onAnswer={(allow, session, persist) => calls.push(!allow ? "deny" : persist ? "save" : session ? "session" : "once")}
        onExitPlan={() => calls.push("exit-plan")}
      />}
      <Composer
        running={running} disabled={!!pending} decisionPending={!!pending}
        collaborationMode="normal" toolApprovalMode="ask" promptMode="coding"
        askWorkflowEnabled={false} stepThinkingEnabled={false} modelLabel="Synthetic"
        onCancel={() => { calls.push("cancel"); return undefined; }}
        onSend={noop} onCycleMode={noop} onSetMode={noop} onSetCollaborationMode={noop}
        onSetToolApprovalMode={noop} onSetAskWorkflow={noop} onSetStepThinking={noop}
        onSetPromptMode={noop} onToggleYoloApprovalMode={noop} onSetGoal={noop}
        onClearGoal={noop} onSwitchModel={noop} onSetEffort={noop}
      />
    </main>
    {settings && <SettingsPanel
      productCapabilities={capabilities} initialTab="appearance" onChanged={noop}
      onClose={() => { calls.push("close"); showSettings(false); }}
    />}
    <AnchoredPopover open={popover} anchorRef={anchor} className="synthetic-popover"
      onClose={() => { calls.push("popover"); showPopover(false); }}>
      <button>Option</button>
    </AnchoredPopover>
  </LocaleProvider>;
}

Object.assign(window, { keyboardFixture: {
  calls,
  arrive: () => arrive(),
  openPopover: () => openPopover(),
  show(tool: string, running: boolean) {
    calls.length = 0;
    root.render(<Scene key={++next} tool={tool} running={running} />);
    return next;
  },
} });
