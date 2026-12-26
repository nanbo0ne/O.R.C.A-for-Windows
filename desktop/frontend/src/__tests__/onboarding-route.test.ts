import assert from "node:assert/strict";
import { webcrypto } from "node:crypto";
import { readFileSync } from "node:fs";
import { register } from "node:module";
import { test, type TestContext } from "node:test";
import { runInNewContext } from "node:vm";
import { act, Children, createElement, isValidElement, type ReactElement, type ReactNode } from "react";
import { createRoot } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import ts from "typescript";
import { LocaleProvider } from "../lib/i18n";
import { connectionMessage, DEFAULT_ONBOARDING_ROUTE, type GatewayConnection, type GatewayRequest, type GatewayCatalog } from "../lib/onboarding";

register("data:text/javascript," + encodeURIComponent(`
  export function load(url, context, next) {
    return new URL(url).pathname.endsWith(".css") ? { format: "module", source: "", shortCircuit: true } : next(url, context);
  }
`));
const { OnboardingOverlay } = await import("../components/OnboardingOverlay");

test("gateway setup is user-initiated only and targets the active chat", () => {
  assert.equal(DEFAULT_ONBOARDING_ROUTE, "workspace");
  const source = ts.createSourceFile("App.tsx", readFileSync(new URL("../App.tsx", import.meta.url), "utf8"),
    ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);
  function overlay(node: ts.Node): ts.JsxSelfClosingElement | undefined {
    if (ts.isJsxSelfClosingElement(node) && node.tagName.getText() === "OnboardingOverlay") return node;
    return ts.forEachChild(node, overlay);
  }
  const element = overlay(source);
  assert.ok(element && ts.isBinaryExpression(element.parent) && element.parent.operatorToken.kind === ts.SyntaxKind.AmpersandAmpersandToken);
  const guard = element.parent.left.getText();
  const tab = element.attributes.properties.find(a => ts.isJsxAttribute(a) && a.name.getText() === "tabId");
  assert.ok(tab && ts.isJsxAttribute(tab) && tab.initializer && ts.isJsxExpression(tab.initializer) && tab.initializer.expression);
  for (const needsOnboarding of [false, true]) for (const gatewayDialog of [false, true]) {
    for (const startupSplashVisible of [false, true]) {
      assert.equal(runInNewContext(guard, { needsOnboarding, gatewayDialog, startupSplashVisible }),
        gatewayDialog && !startupSplashVisible);
    }
  }
  for (const activeTabId of ["chat-a", "chat-b", undefined]) {
    assert.equal(runInNewContext(tab.initializer.expression.getText(), { activeTabId }), activeTabId ?? "");
  }
});

const fixtureKey = "ONLY-TEST-SECRET";
const address = "https://relay.example/v1";
const service: GatewayCatalog = { baseUrl: address, models: [{ id: "gateway-test", context: 4096 }], code: "" };
const connected: GatewayConnection = { code: "", baseUrl: address, reference: "test/gateway-test", applied: true, elapsedMs: 1 };

type Control = ReactElement<{
  children?: ReactNode; id?: string; type?: string; disabled?: boolean; value?: string; autoComplete?: string;
  onClick?: () => void;
  onChange?: (event: { target: { value?: string; checked?: boolean } }) => void;
  onSubmit?: (event: { preventDefault: () => void }) => void;
}>;

async function mount(t: TestContext, { first = false, tabId = "chat-a", language = "en" } = {}) {
  const calls: [string, ...unknown[]][] = [];
  const completed: (GatewayConnection | undefined)[] = [];
  let shown = false;
  const handlers = {
    Settings: async () => ({providerKinds:["openai"]}),
    InspectGatewayModels: async (_address: string, _key: string) => service,
    ConnectGateway: async (_input: GatewayRequest) => connected,
    CancelGatewayCheck: async (_id: string) => true,
  };
  const bridge = new Proxy(handlers, {
    get(target, name: keyof typeof handlers) {
      return (...args: unknown[]) => {
        calls.push([name, ...args]);
        assert.ok(Object.prototype.hasOwnProperty.call(target, name), "unexpected bridge method: " + name);
        return Reflect.apply(target[name], target, args);
      };
    },
  });
  const writes: unknown[][] = [];
  const storage = { getItem: () => null, setItem: (...args: unknown[]) => writes.push(args) };
  const doc = { documentElement: {}, addEventListener() {} };
  const globals = {
    window: { go: { main: { App: bridge } }, HTMLIFrameElement: class {} },
    document: doc, navigator: { language }, IS_REACT_ACT_ENVIRONMENT: true,
    crypto: webcrypto,
    localStorage: storage, sessionStorage: storage,
    requestAnimationFrame: (run: () => void) => run(),
    fetch: () => { calls.push(["fetch"]); assert.fail("network is forbidden"); },
  };
  const old = new Map(Object.keys(globals).map(key => [key, Object.getOwnPropertyDescriptor(globalThis, key)]));
  for (const [key, value] of Object.entries(globals)) Object.defineProperty(globalThis, key, { configurable: true, value });

  // Shallow host: React runs actual hooks, effects and callbacks. Only the
  // native dialog ref is simulated; no browser, Wails, or network is involved.
  const modal = { querySelector() {return null;}, showModal() { shown = true; }, close() { shown = false; } };
  let view!: ReactElement;
  function Probe() {
    view = OnboardingOverlay({ first, tabId, onComplete: result => completed.push(result) });
    (view.props as { ref: { current: typeof modal } }).ref.current = modal;
    return null;
  }
  const root = createRoot({ nodeType: 1, tagName: "DIV", ownerDocument: doc, addEventListener() {} } as unknown as HTMLElement);
  t.after(async () => {
    try {
      await act(async () => root.unmount());
      assert.equal(shown, false);
      assert.deepEqual(writes, [], "no storage of credentials or dialog state");
    } finally {
      for (const key of Object.keys(globals)) {
        const descriptor = old.get(key);
        if (descriptor) Object.defineProperty(globalThis, key, descriptor);
        else Reflect.deleteProperty(globalThis, key);
      }
    }
  });
  await act(async () => root.render(createElement(LocaleProvider, null, createElement(Probe))));
  assert.equal(shown, true);
  assert.deepEqual(calls, [], "opening must not enumerate local services, fetch cloud providers or start installs");

  function control(tag: string, match: (item: Control) => boolean = () => true) {
    const matches: Control[] = [];
    function visit(node: ReactNode) {
      if (!isValidElement<Control["props"]>(node)) return;
      if (node.type === tag && match(node)) matches.push(node);
      Children.forEach(node.props.children, visit);
    }
    visit(view);
    assert.equal(matches.length, 1, "expected one " + tag + " matching " + match);
    return matches[0].props;
  }
  const field = (name: string) => control("input", item => item.props.id === name || item.props.type === name);
  const html = () => renderToStaticMarkup(view);
  function requestId() {
    const input = calls.find(([method]) => method === "ConnectGateway")?.[1] as GatewayRequest | undefined;
    assert.ok(input?.requestId && typeof input.requestId === "string");
    return input.requestId;
  }
  return {
    calls, handlers, completed, field, html, requestId,
    dismiss: () => act(async () => root.render(null)),
    dialog: () => view.props as {
      onKeyDown(event: { key: string; stopPropagation(): void }): void;
      onCancel(event: { preventDefault(): void }): void;
    },
    click: (label: string) => act(async () => {
      const button = control("button", item => Children.toArray(item.props.children).includes(label));
      assert.ok(button.onClick && !button.disabled, label);
      button.onClick();
    }),
    change: (name: string, value: string) => act(async () => {
      const input = field(name);
      assert.ok(input.onChange && !input.disabled);
      input.onChange({ target: { value } });
    }),
    check: (label: string, checked: boolean) => act(async () => {
      const group = control("label", item => Children.toArray(item.props.children).includes(label));
      const input = Children.toArray(group.children).find(node => isValidElement(node) && node.type === "input");
      assert.ok(isValidElement<Control["props"]>(input) && input.props.onChange && !input.props.disabled);
      input.props.onChange({ target: { checked } });
    }),
    submit: () => act(async () => {
      assert.ok(!control("button", item => item.props.type === "submit").disabled);
      control("form").onSubmit!({ preventDefault() {} });
    }),
  };
}

test("the optional API dialog never sends a request on open or cancel", async (t) => {
  const ui = await mount(t, { first: true, language: "zh-CN" });
  assert.match(ui.html(), /<dialog[^>]+aria-modal="true"[^>]+aria-labelledby="connect-title"/);
  assert.match(ui.html(), /id="connect-title">接入第三方 API/);
  assert.match(ui.html(), /type="password"/);
  assert.doesNotMatch(ui.html(), /localhost|Find local servers|本机服务|DeepSeek/i);
  await ui.click("取消");
  assert.deepEqual(ui.calls, []);
  assert.deepEqual(ui.completed, [undefined]);
});

test("advanced editor reads protocols without completing onboarding or querying providers", async (t) => {
  const ui = await mount(t, { first: true });
  await ui.click("Advanced settings");
  assert.deepEqual(ui.completed, []);
  assert.deepEqual(ui.calls, [["Settings"]]);
});

test("manual setup keeps keys out of chat and handles native dialog cancellation without saving", async (t) => {
  const ui = await mount(t);
  let stopped = false;
  let prevented = false;
  ui.dialog().onKeyDown({ key: "Enter", stopPropagation: () => { stopped = true; } });
  assert.ok(stopped, "do not also submit the underlying chat");
  await act(async () => ui.dialog().onCancel({ preventDefault: () => { prevented = true; } }));
  assert.ok(prevented);
  assert.deepEqual(ui.completed, [undefined]);
  assert.deepEqual(ui.calls, []);
});

test("a placeholder, an incomplete source or changing API key cannot implicitly send credentials", async t => {
  const ui = await mount(t);
  await ui.change("studio-address", address);
  await ui.change("password", fixtureKey);
  await ui.check("No key required", true);
  assert.equal(ui.field("password").value, "");
  await ui.check("No key required", false);
  await ui.click("Cancel");
  assert.deepEqual(ui.calls, []);
  assert.deepEqual(ui.completed, [undefined]);
});

test("manual entry sends only the selected chat, endpoint and model; a new address drops the key", async (t) => {
  const ui = await mount(t);
  await ui.change("studio-address", "  " + address + "  ");
  await ui.change("password", fixtureKey);
  assert.equal(ui.field("password").autoComplete, "off");
  await ui.click("Enter model ID");
  await ui.change("studio-model", "  synthetic-chat  ");
  await ui.check("Default for new chats", false);
  assert.deepEqual(ui.calls, []);
  ui.handlers.ConnectGateway = async () => { throw new Error("backend: " + fixtureKey); };
  await ui.submit();
  assert.deepEqual(ui.calls, [["ConnectGateway", {
    requestId: ui.requestId(), address, model: "synthetic-chat", key: fixtureKey, tabId: "chat-a", makeDefault: false, manual: true,
  }]]);
  assert.deepEqual(ui.completed, []);
  assert.ok(ui.html().includes(connectionMessage("unknown", "en")));
  // React serializes the controlled password value in static markup. Only
  // that field may carry the synthetic credential, never an alert or label.
  assert.ok(!ui.html().replace(/<input [^>]*type="password"[^>]*>/g, "").includes(fixtureKey));
  await ui.change("studio-address", "https://different.example/v1");
  assert.equal(ui.field("password").value, "");
  await ui.check("No key required", true);
  await ui.click("List models");
  assert.deepEqual(ui.calls.slice(1), [["InspectGatewayModels", "https://different.example/v1", ""]]);
});

test("reading the explicit gateway catalog does not auto-connect or replace an existing default", async (t) => {
  const ui = await mount(t, { tabId: "chat-b" });
  await ui.change("studio-address", address);
  await ui.check("No key required", true);
  await ui.click("List models");
  assert.deepEqual(ui.calls, [["InspectGatewayModels", address, ""]]);
  assert.ok(ui.html().includes("gateway-test"));
  const unchanged = { ...connected, applied: false };
  ui.handlers.ConnectGateway = async () => unchanged;
  await ui.submit();
  assert.deepEqual(ui.calls.slice(1), [["ConnectGateway", {
    requestId: ui.requestId(), address, model: "gateway-test", key: "", tabId: "chat-b", makeDefault: false, manual: false,
  }]]);
  assert.deepEqual(ui.completed, [unchanged]);
});

test("cancelling a pending check targets its request, not the conversation or the default model", async (t) => {
  const ui = await mount(t);
  await ui.change("studio-address", address);
  await ui.check("No key required", true);
  await ui.click("List models");
  let finish!: (value: GatewayConnection) => void;
  ui.handlers.ConnectGateway = () => new Promise(resolve => { finish = resolve; });
  await ui.submit();
  await ui.click("Cancel test");
  assert.deepEqual(ui.calls.slice(2), [["CancelGatewayCheck", ui.requestId()]]);
  await act(async () => finish({ ...connected, applied: false, code: "cancelled" }));
  assert.deepEqual(ui.completed, []);
  assert.doesNotMatch(ui.html(), /role="alert"/);
});

test("unmounting setup cancels the chat's check and ignores a late successful reply", async (t) => {
  const ui = await mount(t);
  await ui.change("studio-address", address);
  await ui.check("No key required", true);
  await ui.click("List models");
  let finish!: (value: GatewayConnection) => void;
  ui.handlers.ConnectGateway = () => new Promise(resolve => { finish = resolve; });
  await ui.submit();
  await ui.dismiss();
  await act(async () => finish(connected));
  assert.deepEqual(ui.calls.slice(2), [["CancelGatewayCheck", ui.requestId()]]);
  assert.deepEqual(ui.completed, []);
});
