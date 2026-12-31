import { exitDelay } from "../lib/windowsMotion";
import { useDeferredClose } from "../lib/useMountTransition";
import { lazy, Suspense, useEffect, useRef, useState } from "react";
import { ArrowRight, CircleAlert, KeyRound, LoaderCircle, RefreshCw, Settings2, X } from "lucide-react";
import { app } from "../lib/bridge";
import { useI18n } from "../lib/i18n";
import { connectionMessage, type GatewayCatalog, type GatewayConnection } from "../lib/onboarding";
import { SourceCatalog } from "./SourceCatalog";
import "./StudioConnect.css";
import "./SourceCatalog.css";

const AdvancedEditor = lazy(() => import("./SettingsPanel").then(m => ({ default: m.ProviderEditor })));

interface Props {
  tabId: string;
  first?: boolean;
  onComplete: (result?: GatewayConnection) => void;
}

export function OnboardingOverlay({ tabId, first = false, onComplete }: Props) {
  const { status: dialogPhase, requestClose } = useDeferredClose(() => onComplete(), exitDelay());
  const { locale } = useI18n();
  const zh = locale === "zh";
  const [address,setAddress] = useState("");
  const [key,setKey] = useState("");
  const [keyless,setKeyless] = useState(false);
  const [model,setModel] = useState("");
  const [enabled,setEnabled] = useState<string[]>([]);
  const [choosing,setChoosing] = useState(false);
  const [advanced,setAdvanced] = useState<string[]>();
  const [saving,setSaving] = useState(false);
  const [manual,setManual] = useState(false);
  const [service,setService] = useState<GatewayCatalog>();
  const [code,setCode] = useState("");
  const [busy,setBusy] = useState<"list"|"verify"|"">("");
  const [makeDefault,setDefault] = useState(first);
  const [stopping,setStopping] = useState(false);
  const dialog = useRef<HTMLDialogElement>(null);
  const request = useRef("");
  const mounted = useRef(false);
  const keyField = useRef<HTMLInputElement>(null);
  const addressField = useRef<HTMLInputElement>(null);

  useEffect(() => {
    mounted.current = true;
    const element = dialog.current!;
    element.showModal();
    addressField.current?.focus({ preventScroll: true });
    return () => {
      mounted.current = false;
      if (request.current) void app.CancelGatewayCheck(request.current).catch(() => {});
      element.close();
    };
  }, []);

  function accept(data: GatewayCatalog) {
    if (data.baseUrl && data.baseUrl !== address) setAddress(data.baseUrl);
    setService(data);
    setManual(!data.models.length && ["format","path","empty"].includes(data.code));
    if (data.models.length > 1) {
      setChoosing(true);
    } else if (data.models.length && !enabled.length) {
      setEnabled([data.models[0].id]);
      setModel(data.models[0].id);
    }
    setCode(data.code);
    if (data.models.length <= 1 && (!data.code || ["format","path","empty"].includes(data.code))) {
      requestAnimationFrame(() => {
        if (!mounted.current) return;
        const field = dialog.current?.querySelector<HTMLElement>("#studio-model");
        field?.focus({preventScroll:true});
        field?.scrollIntoView({ block: "nearest" });
      });
    }
    if (data.code === "auth") {
      setKeyless(false);
      requestAnimationFrame(() => keyField.current?.focus());
    }
  }

  function clearCatalog() {
    setCode(""); setService(undefined); setModel(""); setManual(false); setEnabled([]);
  }

  const canRead = !!address.trim() && (keyless || !!key.trim());
  async function inspect() {
    if (busy || !canRead) return;
    setBusy("list"); setCode("");
    try {
      const next = await app.InspectGatewayModels(address.trim(), key);
      if (mounted.current) accept(next);
    } catch { clearCatalog(); setCode("unknown"); }
    finally { setBusy(""); }
  }

  async function connect() {
    if (busy || !canRead || !model.trim()) return;
    setBusy("verify"); setCode(""); setStopping(false);
    try {
      const requestId = Array.from(crypto.getRandomValues(new Uint8Array(16)), b => b.toString(16).padStart(2,"0")).join("");
      request.current = requestId;
      const otherModels = enabled.filter(id => id !== model.trim());
      const result = await app.ConnectGateway({
        requestId, address: address.trim(), model: model.trim(), key, tabId, makeDefault,
        manual: manual || !service?.models.some(item => item.id === model),
        ...(otherModels.length ? { enabled: otherModels } : {}),
      });
      if (!mounted.current) return;
      if (!result.code) {
        request.current = "";
        setKey("");
        onComplete(result);
      } else if (result.code !== "cancelled") {
        setCode(result.code);
        if (result.code === "auth") {
          setKeyless(false);
          requestAnimationFrame(() => keyField.current?.focus());
        }
      }
    } catch { setCode("unknown"); }
    finally { request.current = ""; setBusy(""); setStopping(false); }
  }

  async function exit(manage = false) {
    if (saving) return;
    if (manage) {
      setSaving(true);
      try {
        const settings = await app.Settings();
        if (mounted.current) { setAdvanced(settings.providerKinds ?? []); setCode(""); }
      } catch { setCode("config"); }
      finally { setSaving(false); }
      return;
    }
    if (busy === "verify") {
      if (stopping) return;
      setStopping(true);
      try { await app.CancelGatewayCheck(request.current); }
      catch { setStopping(false); }
      return;
    }
    setKey("");
    requestClose();
  }

  const selected = service?.models.find((item) => item.id === model);
  const blocked = Boolean(busy) || saving;
  const validating = busy === "verify";
  const canSubmit = canRead && !!model.trim();
  const close = zh ? "取消" : "Cancel";

  return <dialog data-state={dialogPhase} className="studio-connect" aria-modal="true" aria-labelledby="connect-title" ref={dialog}
    onKeyDown={e => e.stopPropagation()}
    onCancel={e => {
      e.preventDefault();
      if (advanced && !saving) { setCode(""); setAdvanced(undefined); }
      else void exit();
    }}>
    {advanced ? <div className="source-advanced">
      <h2 id="connect-title">{zh ? "自定义模型 API" : "Custom model API"}</h2>
      <Suspense fallback={<LoaderCircle className="studio-spin"/>}>
        <AdvancedEditor kinds={advanced} busy={saving}
          seed={{ baseUrl: address.trim(), key, keyless, enabled, manual: manual ? model.trim() : "" }}
          onCancel={() => { setCode(""); setAdvanced(undefined); }}
          onSave={async draft => {
            setSaving(true); setCode("");
            try {
              await app.SaveProvider(draft);
              setKey("");
              onComplete({ code: "", applied: false, reference: draft.name + "/" + draft.default, elapsedMs: 0, baseUrl: draft.baseUrl });
            } catch { setCode("config"); }
            finally { setSaving(false); }
          }}/>
      </Suspense>
      {code && <p role="alert">{zh ? "保存失败，请检查名称是否重复、地址及密钥是否有效。" : "Could not save. Check the name, URL and credentials."}</p>}
    </div> : <form onSubmit={e => { e.preventDefault(); void (canSubmit ? connect() : inspect()); }}>
      <header>
        <span className="studio-connect-brand"><KeyRound size={16}/> {zh ? "模型来源" : "Model source"}</span>
        <button type="button" aria-label={zh ? "关闭" : "Close"} disabled={stopping} onClick={() => void exit()}><X size={17}/></button>
      </header>
      <div className="studio-connect-body">
        <h2 id="connect-title">{zh ? "接入第三方 API" : "Connect your API"}</h2>
        <div className="studio-protocol">OpenAI Chat Completions</div>
        <label htmlFor="studio-address">{zh ? "接口地址" : "Base URL"}</label>
        <input id="studio-address" ref={addressField} dir="ltr" placeholder="https://api.example.com/v1" disabled={blocked} value={address} spellCheck={false} autoComplete="off"
          onKeyDown={e => {
            if (e.key !== "Enter" || e.nativeEvent.isComposing) return;
            e.preventDefault();
            if (!keyless) keyField.current?.focus(); else void inspect();
          }}
          onChange={e => {
            const next = e.target.value;
            if (address.trim() && next.trim() !== address.trim() && key) setKey("");
            setAddress(next); clearCatalog();
          }}/>
        <div className="studio-key-heading">
          <label htmlFor="studio-key">API Key</label>
          <label><input type="checkbox" checked={keyless} disabled={blocked} onChange={e => { setKeyless(e.target.checked); setKey(""); clearCatalog(); }}/>
            {zh ? "无需密钥" : "No key required"}</label>
        </div>
        <input id="studio-key" type="password" ref={keyField} placeholder={keyless ? "" : zh ? "粘贴中转站提供的密钥" : "Paste your API key"} disabled={blocked || keyless} value={key} autoComplete="off" spellCheck={false}
          onKeyDown={e => {
            if (e.key !== "Enter" || e.nativeEvent.isComposing) return;
            e.preventDefault(); void inspect();
          }}
          onChange={e => { setKey(e.target.value); setCode(""); setService(undefined); setEnabled([]); if (!manual) setModel(""); }}/>
        <div className="studio-connect-options">
          <button type="button" disabled={blocked || !canRead} onClick={() => void inspect()}>
            {busy === "list" ? <LoaderCircle size={15} className="studio-spin"/> : <RefreshCw size={15}/>}
            {zh ? "读取模型" : "List models"}
          </button>
          <button type="button" disabled={blocked} aria-pressed={manual} onClick={() => {
            if (manual && !enabled.length) { setChoosing(true); return; }
            setManual(!manual); setModel(manual ? enabled[0] : ""); setCode("");
          }}>
            {manual ? (zh ? "从列表选择" : "Select from list") : (zh ? "手动填写模型 ID" : "Enter model ID")}
          </button>
        </div>
        {!!service?.models.length && <button type="button" className="source-edit-models" disabled={blocked} onClick={() => setChoosing(true)}>
          {zh ? `选择模型 · 已选 ${enabled.length} 个` : `Choose models · ${enabled.length} selected`}
        </button>}
        {(manual || !!enabled.length) && <>
          <label htmlFor="studio-model">{manual ? "Model ID" : zh ? "验证模型" : "Model to test"}</label>
          {manual ? <input id="studio-model" value={model} placeholder="Model ID" disabled={blocked} spellCheck={false} onChange={e => {setModel(e.target.value);setCode("");}}/>
            : <select id="studio-model" disabled={blocked} value={model} onChange={e=>{setModel(e.target.value);setCode("");}}>
              {enabled.map(id => <option key={id} value={id}>{id}</option>)}
            </select>}
          {selected && <div className="studio-connect-meta">
            {!!selected.context && <span>{selected.context.toLocaleString()} tokens</span>}
            {selected.vision && <span>{zh ? "图片输入" : "Vision"}</span>}
            {selected.tools === false && <span>{zh ? "服务未声明工具支持" : "Tool support not advertised"}</span>}
          </div>}
          {!first && <label className="studio-checkbox"><input type="checkbox" checked={makeDefault} disabled={blocked} onChange={e=>setDefault(e.target.checked)}/>{zh ? "作为新会话的默认模型" : "Default for new chats"}</label>}
        </>}
      </div>
      <div className="studio-connect-end">
        {code && <p role="alert"><CircleAlert size={16}/>{connectionMessage(code,locale)}</p>}
        {canSubmit && <p role="status">{zh ? "验证工具调用可能产生少量费用。不会发送会话或文件。" : "Testing tools may incur a small charge. No chats or files are sent."}</p>}
        <footer>
        <button type="button" disabled={blocked} onClick={() => void exit(true)}><Settings2 size={15}/>{zh ? "高级设置" : "Advanced settings"}</button>
        <button type="button" disabled={(blocked && !validating) || stopping} onClick={() => void exit()}>{validating ? (zh ? "取消测试" : "Cancel test") : close}</button>
        <button type="submit" className="studio-primary" disabled={blocked || !canSubmit}>
          {validating ? <LoaderCircle className="studio-spin" size={15}/> : <ArrowRight size={15}/>}
          {validating ? (zh ? "验证中" : "Testing") : (zh ? "测试并连接" : "Test & connect")}
        </button>
        </footer>
      </div>
    </form>}
    {choosing && <SourceCatalog available={service?.models.map(item => item.id) ?? []}
      selected={manual && model.trim() ? [...new Set([...enabled, model.trim()])] : enabled}
      onDismiss={() => setChoosing(false)}
      onApply={ids => {
        setEnabled(ids);
        setModel(ids.includes(model.trim()) ? model.trim() : ids[0] || "");
        setManual(false); setChoosing(false); setCode("");
        requestAnimationFrame(() => dialog.current?.querySelector<HTMLElement>("#studio-model")?.focus());
      }}/>}
  </dialog>;
}
