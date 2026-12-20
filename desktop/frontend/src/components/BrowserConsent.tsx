import { useState } from "react";
import { Check, X } from "lucide-react";
import type { BrowserApproval } from "../lib/bridge";
import { useT, type Translator } from "../lib/i18n";

const prompts = {
  expose: ["browser.ask.read", "browser.ask.readInfo"],
  navigate: ["browser.ask.navigate", "browser.ask.navigateInfo"],
  popup: ["browser.ask.popup", "browser.ask.popupInfo"],
  screenshot: ["browser.ask.screenshot", "browser.ask.screenshotInfo"],
  file: ["browser.ask.file", "browser.ask.fileInfo"],
} as const;
const actions = ["click", "dblclick", "type", "clear", "drag", "key", "tab", "search", "navigate", "select", "upload", "viewport", "find"] as const;

function message(t: Translator, request: BrowserApproval) {
  if (request.kind === "action") {
    const kind = actions.find(k => k === request.action?.kind);
    if (kind) return [t(`browser.ask.${kind}`), t("browser.ask.once")];
  } else if (request.kind && Object.prototype.hasOwnProperty.call(prompts, request.kind)) {
    const [title, body] = prompts[request.kind as keyof typeof prompts];
    return [t(title), t(body)];
  }
  return [t("browser.approvalTitle", { origin: request.origin }), request.reason];
}

// Page labels and URLs are untrusted. Isolate them from the permission text
// and make embedded directional overrides and control characters visible.
function literal(value: string) {
  return value.replace(/[\u0000-\u001f\u007f\u061c\u200e\u200f\u202a-\u202e\u2066-\u2069]/g,
    c => "\\u" + c.charCodeAt(0).toString(16).padStart(4, "0"));
}

function element(name: string | undefined, id: string | undefined, x = 0, y = 0) {
  if (!id) return `(${x}, ${y})`;
  return name ? `${name} · ${id}` : id;
}

export function BrowserConsent({ request, onDecision }: {
  request: BrowserApproval;
  onDecision: (allow: boolean) => Promise<unknown>;
}) {
  const t = useT();
  const [waiting, setWaiting] = useState(false);
  const [title, info] = message(t, request);
  const a = request.action;
  const row = (label: string, value?: string) => value && <div><dt>{label}</dt><dd><bdi>{literal(value)}</bdi></dd></div>;
  const target = a && (a.elementId || a.kind === "click" || a.kind === "drag")
    ? element(request.target, a.elementId, a.x, a.y) : a?.tabId;
  const decide = (allow: boolean) => {
    if (waiting) return;
    setWaiting(true);
    void onDecision(allow).finally(() => setWaiting(false));
  };
  return <div className="browser-panel__approval browser-consent" role="alert" data-kind={request.kind}>
    <div>
      <strong>{title}</strong>
      <dl>
        {row(t("browser.ask.page"), request.url || request.origin)}
        {row(t("browser.ask.recipient"), request.recipient)}
        {row(t("browser.ask.target"), target)}
        {a?.kind === "drag" && row(t("browser.ask.to"), element(request.toTarget, a.toElementId, a.toX, a.toY))}
        {a?.kind === "navigate" && row(t("browser.ask.destination"), a.url)}
        {a && row(t("browser.ask.value"), a.kind === "viewport" ? `${a.width ?? 0} × ${a.height ?? 0}` :
          a.kind === "key" ? a.key : a.kind === "type" || a.text ? JSON.stringify(a.text) : undefined)}
        {request.fileName && row(t("browser.ask.value"), request.fileName + " · " + t("browser.ask.bytes", { count: request.fileBytes ?? 0 }))}
        {row("SHA-256", request.sha256)}
      </dl>
      <p>{info}</p>
      {info !== request.reason && <details><summary>{t("browser.ask.parameter")}</summary><p><bdi>{literal(request.reason)}</bdi></p></details>}
    </div>
    <button type="button" disabled={waiting} onClick={e => { if (e.detail <= 1) decide(true); }}>
      <Check size={14} />{request.kind ? t("browser.ask.button") : t("browser.allow")}
    </button>
    <button type="button" disabled={waiting} onClick={() => decide(false)}><X size={14} />{t("browser.deny")}</button>
  </div>;
}
