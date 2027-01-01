import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { act, Children, createElement, isValidElement, type ReactElement, type ReactNode } from "react";
import { createRoot } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { SettingsPanel } from "../components/SettingsPanel";
import { canChangeComputerUseAuthorization, localDownloadActions, wrappedFocusIndex } from "../lib/settingsPanelState";
import { app } from "../lib/bridge";
import { LocaleProvider } from "../lib/i18n";
import type { ComputerUseCapabilities, SettingsTab } from "../lib/types";
import { en } from "../locales/en";
import { zh } from "../locales/zh";

test("download recovery, modal focus and authorization gates", () => {
  for (const [state, actions] of Object.entries({
    downloading: ["pause", "cancel"], paused: ["resume", "cancel"], queued: ["cancel"],
    verifying: ["cancel"], failed: ["retry"], cancelled: ["redownload"], completed: [],
  })) assert.deepEqual(localDownloadActions(state), actions, state);
  assert.equal(wrappedFocusIndex(2, 3, false), 0);
  assert.equal(wrappedFocusIndex(0, 3, true), 2);
  assert.equal(wrappedFocusIndex(-1, 3, false), 0);
  assert.equal(wrappedFocusIndex(-1, 3, true), 2);
  assert.equal(wrappedFocusIndex(0, 0, false), -1);

  const legacy: ComputerUseCapabilities = {
    platform: "windows", supported: true, screenCapture: true, uiAutomation: true,
    inputInjection: true, overlay: true, emergencyStop: true,
  };
  assert.ok(canChangeComputerUseAuthorization(legacy, false));
  for (const caps of [{ supported: false, temporarilyDisabled: true }, { supported: true, temporarilyDisabled: true },
    { supported: false }, null, undefined]) {
    assert.equal(canChangeComputerUseAuthorization(caps, false), false);
    assert.equal(canChangeComputerUseAuthorization(caps, true), true, "existing approvals remain revocable");
  }
  for (const key of ["temporarilyDisabled", "disabledModelHint", "disabledAccessHint", "authorizationUnavailable"] as const) {
    assert.ok(en[`settings.computer.${key}`] && zh[`settings.computer.${key}`]);
  }
  assert.equal(en["settings.tab.localAI"], "Local AI");
  assert.equal(zh["settings.tab.localAI"], "本地 AI");
  assert.equal(en["settings.localAI.redownload"], "Download again");
  assert.equal(zh["settings.localAI.redownload"], "重新下载");
});

test("disabled computer use: browser mock rejects new grants, keeps the model and allows revocation", async (t) => {
  assert.equal(typeof window, "undefined", "use the in-memory browser mock only");
  const saved = Object.getOwnPropertyDescriptor(globalThis, "localStorage");
  Object.defineProperty(globalThis, "localStorage", { configurable: true, value: { getItem: () => null } });
  t.after(() => {
    if (saved) Object.defineProperty(globalThis, "localStorage", saved);
    else Reflect.deleteProperty(globalThis, "localStorage");
  });
  const initial = await app.Settings();
  const state = await app.GetComputerUseState();
  assert.equal(state.capabilities.temporarilyDisabled, true);
  assert.equal(state.capabilities.supported, false);
  assert.equal(state.approved, initial.computerUseFullAccessApproved);
  assert.equal(state.modelRef, initial.computerControlModel);
  const model = "fixture/control";
  try {
    await app.SetSubagentModel("fixture/worker");
    await app.SetComputerControlModel(model);
    assert.equal((await app.Settings()).subagentModel, "fixture/worker");
    await assert.rejects(app.SetComputerUseFullAccess(true));
    assert.equal((await app.Settings()).computerUseFullAccessApproved, initial.computerUseFullAccessApproved);
    assert.equal((await app.GetComputerUseState()).capabilities.supported, false);
    await app.SetComputerUseFullAccess(false);
    assert.equal((await app.Settings()).computerUseFullAccessApproved, false);
    await app.SetSubagentModel("fixture/other");
    assert.equal((await app.Settings()).computerControlModel, model);
  } finally {
    await app.SetComputerControlModel(initial.computerControlModel);
    await app.SetSubagentModel(initial.subagentModel ?? "");
  }
});

type Item = ReactElement<{
  children?: ReactNode; tab?: SettingsTab; disabled?: boolean; className?: string;
  value?: string; hint?: string; role?: string; onClick?: () => void;
}>;

function elements(tree: ReactNode) {
  const items: Item[] = [];
  function visit(node: ReactNode) {
    if (!isValidElement<Item["props"]>(node)) return;
    items.push(node);
    Children.forEach(node.props.children, visit);
  }
  Children.forEach(tree, visit);
  return items;
}

test("settings retry, local entry, computer restrictions and deferred window style preferences", async (t) => {
  const calls: string[] = [];
  const events: string[] = [];
  const stored = new Map<string, string>();
  let failRead = true;
  let failSave = false;
  let changes = 0;
  const settings = {
    providers: [], portableQA: false, desktopUIStyle: "modern", computerControlModel: "fixture/missing",
    computerUseFullAccessApproved: false,
  };
  const allowed = {
    async Settings() {
      if (failRead) throw new Error("synthetic-private-detail");
      return { ...settings };
    },
    async SetDesktopUIStyle(style: string) {
      if (failSave) throw new Error("cannot save style");
      settings.desktopUIStyle = style;
    },
    async GetComputerUseState() {
      return { capabilities: { supported: false, temporarilyDisabled: true } };
    },
  };
  const bridge = new Proxy(allowed, {
    get(target, name: keyof typeof allowed) {
      calls.push(name);
      assert.ok(Object.prototype.hasOwnProperty.call(target, name), "unexpected bridge method: " + name);
      return target[name];
    },
  });
  const doc = Object.assign(new EventTarget(), { documentElement: {}, activeElement: null });
  const globals = {
    window: { go: { main: { App: bridge } }, HTMLIFrameElement: class {},
      dispatchEvent: (event: Event) => events.push(event.type) },
    document: doc, HTMLElement: class {}, CustomEvent: class extends Event {},
    requestAnimationFrame: (fn: () => void) => fn(), cancelAnimationFrame() {},
    IS_REACT_ACT_ENVIRONMENT: true, navigator: { language: "en" },
    localStorage: {
      getItem: (key: string) => stored.get(key) ?? null,
      setItem: (key: string, value: string) => stored.set(key, value),
    },
    fetch: () => { calls.push("fetch"); assert.fail("network is forbidden"); },
  };
  for (const [key, value] of Object.entries(globals)) {
    const old = Object.getOwnPropertyDescriptor(globalThis, key);
    Object.defineProperty(globalThis, key, { configurable: true, value });
    t.after(() => {
      if (old) Object.defineProperty(globalThis, key, old);
      else Reflect.deleteProperty(globalThis, key);
    });
  }
  const root = createRoot({ nodeType: 1, tagName: "DIV", ownerDocument: doc, addEventListener() {} } as unknown as HTMLElement);
  let panel!: ReactElement;
  let archivesOpened = 0;
  let section: ReactNode;
  // Keep the page's hooks on a separate React fiber. Only the currently
  // selected settings section is run, with synthetic backend results.
  function Page({ item }: { item: Item }) {
    const Section = item.type as (props: Item["props"]) => ReactNode;
    section = Section(item.props);
    return null;
  }
  function Probe({ tab }: { tab: SettingsTab }) {
    panel = SettingsPanel({ initialTab: tab, onClose: () => assert.fail("unexpected close"), onChanged: () => { changes++; },
      onOpenArchive: () => { archivesOpened++; },
      productCapabilities: { edition: "engineering", promptModes: ["coding"], assistantMemoryEnabled: false } });
    const page = elements(panel).find(item => item.props.tab && isValidElement(item.props.children));
    if (!page) { section = null; return null; }
    return createElement(Page, { key: page.props.tab, item: page.props.children as Item });
  }
  const open = (tab: SettingsTab) => act(async () => {
    root.render(createElement(LocaleProvider, null, createElement(Probe, { tab, key: tab })));
  });
  const markup = () => renderToStaticMarkup(createElement(LocaleProvider, null, panel));
  const button = (label: string) => {
    const matches = elements([panel, section]).filter(item => item.type === "button" && Children.toArray(item.props.children).includes(label));
    assert.equal(matches.length, 1, label);
    return matches[0].props;
  };
  const click = (label: string) => act(async () => {
    const action = button(label);
    assert.ok(action.onClick && !action.disabled, label);
    action.onClick();
  });

  try {
    await open("providers");
    const archive = elements(panel).find(item => item.type === "button" && renderToStaticMarkup(item).includes(en["history.trashTitle"]));
    assert.ok(archive?.props.onClick && !archive.props.disabled);
    archive.props.onClick();
    assert.equal(archivesOpened, 1);
    assert.deepEqual(calls, ["Settings"]);
    assert.match(markup(), /role="dialog"[^>]*aria-modal="true"[^>]*aria-labelledby="settings-dialog-title"/);
    assert.ok(markup().includes(en["settings.loadFailed"]));
    assert.doesNotMatch(markup(), /synthetic-private-detail/);
    failRead = false;
    await click(en["settings.retryLoad"]);
    assert.ok(!markup().includes(en["settings.loadFailed"]));
    assert.deepEqual(events, []);
    await click(en["settings.connectGateway"]);
    assert.deepEqual(events, ["orca:connect-gateway"]);
    assert.deepEqual(calls, ["Settings", "Settings"], "no discovery, cloud lookup or install when opening the dialog");

    settings.portableQA = true;
    await open("models");
    assert.ok(!markup().includes(en["settings.connectGateway"]));
    settings.portableQA = false;
    await open("computer");
    const unavailable = button(en["settings.computer.authorizationUnavailable"]);
    assert.ok(unavailable.disabled && unavailable.onClick);
    await act(async () => unavailable.onClick!());
    assert.deepEqual(calls.splice(0), ["Settings", "Settings", "Settings", "Settings", "GetComputerUseState"]);
    const computer = elements(section);
    const status = computer.find(item => item.props.role === "status");
    assert.ok(status && renderToStaticMarkup(status).includes(en["settings.computer.temporarilyDisabled"]));
    const select = computer.find(item => item.type === "select");
    assert.ok(select && !select.props.disabled && select.props.value === settings.computerControlModel);
    assert.ok(computer.some(item => item.type === "option" && item.props.value === settings.computerControlModel));
    assert.ok(computer.some(item => item.props.hint === en["settings.computer.disabledModelHint"]));
    assert.ok(!markup().includes(en["settings.computer.authorize"] + "</small>"));

    await open("appearance");
    assert.ok(markup().includes(en["settings.uiStyleHint"]));
    failSave = true;
    await click(en["settings.uiStyleClassic"]);
    assert.ok(markup().includes("cannot save style"));
    assert.equal(changes, 0);
    assert.equal(stored.has("orca-ui-style"), false);
    assert.deepEqual(calls.splice(0), ["Settings", "SetDesktopUIStyle"]);
    failSave = false;
    for (const [value, label] of [["classic", en["settings.uiStyleClassic"]], ["modern", en["settings.uiStyleModern"]]]) {
      await click(label);
      assert.equal(settings.desktopUIStyle, value);
      assert.equal(stored.get("orca-ui-style"), value);
      assert.match(button(label).className ?? "", /set-seg__btn--on/);
      assert.deepEqual(calls.splice(0), ["SetDesktopUIStyle", "Settings"], "save and reload without restarting");
      assert.ok(markup().includes(en["settings.restartNow"]));
      await click(en["settings.restartLater"]);
      assert.ok(!markup().includes(en["settings.restartNow"]));
    }
    assert.equal(changes, 2, "the parent refreshes after each successful switch");
    assert.deepEqual(events, ["orca:connect-gateway"]);
  } finally {
    await act(async () => root.unmount());
  }
});

test("custom provider, focus scope and gated runtime recovery", () => {
  // The managed-runtime page is gated off in Studio. Keep its existing
  // recovery guarantees even when it cannot be mounted through navigation.
  const settings = readFileSync(new URL("../components/SettingsPanel.tsx", import.meta.url), "utf8");
  assert.match(settings, /useState\(initial\?\.kind\s*\|\|\s*"openai"\)/);
  assert.match(settings, /kind:\s*kind\.trim\(\)\s*\|\|\s*"openai"/);
  assert.match(settings, /element\.inert\s*=\s*true/);
  assert.match(settings, /returnFocusRef\.current\?\.focus\(/);
  assert.match(settings, /data-anchored-popover=['"]active['"]/);
  assert.match(settings, /onPortalKeyDown/);
  assert.match(settings, /settings\.localAI\.operationFailed/);
  assert.doesNotMatch(settings, /StartGatewayModelDownload\(model\.id\)\.then\(reload\)/);
  assert.match(settings, /if\s*\(!refreshed\)\s*setRetryAction\([^;]*\breload\(\)/);
  assert.doesNotMatch(settings, /if\s*\(!refreshed\)\s*setRetryAction\([^;]*runLocalAction\(/);
  assert.match(settings, /catalogRef\.current/);
  assert.match(settings, /gpuDetectionFailed/);
});
