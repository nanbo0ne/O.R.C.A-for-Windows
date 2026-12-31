import { useCallback, useEffect, useRef, useState } from "react";
import { ExternalLink, Loader2, LogOut, RefreshCw, UserRound } from "lucide-react";
import { app, type WhaleStackDeviceView, type WhaleStackStatusView } from "../lib/bridge";
import { useT } from "../lib/i18n";
import { resetWhaleCatalogSync, syncWhaleCatalog } from "../lib/whaleCatalogSync";
import { WhaleSignInOwner } from "../lib/whaleSignIn";
import { MotionMenu } from "./MotionMenus";

type SignInPhase = { kind: "idle" } | { kind: "starting" } | { kind: "waiting"; device: WhaleStackDeviceView } | { kind: "failed"; message: string };

// The capsule answers "who am I signed in as" without a trip through settings.
// Signing in happens in the real browser: the app only carries a one-time code,
// so the password is typed on the login origin and never reaches this process.
export function AccountCapsule() {
  const t = useT();
  const [status, setStatus] = useState<WhaleStackStatusView>({ signedIn: false });
  const [open, setOpen] = useState(false);
  const [phase, setPhase] = useState<SignInPhase>({ kind: "idle" });
  const [refreshing, setRefreshing] = useState(false);
  const [signingOut, setSigningOut] = useState(false);
  const [confirmSignOut, setConfirmSignOut] = useState(false);
  const [signOutError, setSignOutError] = useState("");
  const statusGeneration = useRef(0);
  const signOutPending = useRef(false);
  const rootRef = useRef<HTMLDivElement | null>(null);
  const owner = useRef(new WhaleSignInOwner());

  const cancelSignIn = useCallback(() => {
    const id = owner.current.cancel();
    if (id) void app.WhaleStackCancelSignIn(id).catch(() => undefined);
    setPhase({ kind: "idle" });
    setOpen(false);
  }, []);

  useEffect(() => () => {
    const id = owner.current.cancel();
    if (id) void app.WhaleStackCancelSignIn(id).catch(() => undefined);
  }, []);

  const refresh = useCallback(() => {
    const generation = ++statusGeneration.current;
    void app.WhaleStackStatus().then((next) => {
      if (generation === statusGeneration.current) setStatus(next ?? { signedIn: false });
    }).catch(() => undefined);
  }, []);

  const signOut = useCallback(async () => {
    if (signOutPending.current) return;
    signOutPending.current = true;
    setSigningOut(true);
    setSignOutError("");
    statusGeneration.current++;
    const id = owner.current.cancel();
    if (id) void app.WhaleStackCancelSignIn(id).catch(() => undefined);
    resetWhaleCatalogSync();
    const cutoff = owner.current.begin()!;
    owner.current.cancel();
    try {
      await app.WhaleStackSignOut(cutoff);
      statusGeneration.current++;
      setStatus({ signedIn: false });
      setPhase({ kind: "idle" });
      setConfirmSignOut(false);
      setOpen(false);
      window.dispatchEvent(new CustomEvent("orca:whalestack-signed-in"));
      window.dispatchEvent(new Event("orca:whalestack-models"));
    } catch (err) {
      const message = String(err);
      setSignOutError(message.includes("whalestack_signout_busy") ? t("account.signOutBusy")
        : message.includes("whalestack_signout_shared_credential") ? t("account.signOutShared") : t("account.signOutFailed"));
      refresh();
    } finally {
      signOutPending.current = false;
      setSigningOut(false);
    }
  }, [t, refresh]);

  useEffect(() => {
    refresh();
  }, [refresh]);

  useEffect(() => {
    if (!open) return;
    const onPointer = (event: MouseEvent) => {
      if (!rootRef.current?.contains(event.target as Node)) setOpen(false);
    };
    const onKey = (event: KeyboardEvent) => {
      if (event.key === "Escape") setOpen(false);
    };
    window.addEventListener("mousedown", onPointer);
    window.addEventListener("keydown", onKey);
    return () => {
      window.removeEventListener("mousedown", onPointer);
      window.removeEventListener("keydown", onKey);
    };
  }, [open]);

  useEffect(() => {
    const onSignedIn = () => refresh();
    const onModels = () => refresh();
    window.addEventListener("orca:whalestack-signed-in", onSignedIn);
    window.addEventListener("orca:whalestack-models", onModels);
    return () => {
      window.removeEventListener("orca:whalestack-signed-in", onSignedIn);
      window.removeEventListener("orca:whalestack-models", onModels);
    };
  }, [refresh]);

  // The relay decides which models the account can reach, and the serving model
  // can change underneath us; a pull here updates every picker at once because
  // they all read the same provider entry.
  const refreshModels = useCallback(async () => {
    setRefreshing(true);
    try {
      await syncWhaleCatalog();
      refresh();
    } catch {
      // Keep the last known list: a flaky relay must not empty the picker.
    } finally {
      setRefreshing(false);
    }
  }, [refresh]);

  useEffect(() => {
    if (!status.signedIn || signingOut) return;
    const update = () => { if (!document.hidden) void syncWhaleCatalog().catch(() => {}); };
    const timer = window.setInterval(update, 10000);
    window.addEventListener("focus", update); document.addEventListener("visibilitychange", update);
    if (open) update();
    return () => { clearInterval(timer);window.removeEventListener("focus",update);document.removeEventListener("visibilitychange",update); };
  }, [status.signedIn, open, signingOut]);

  const startSignIn = useCallback(async () => {
    if (signOutPending.current) return;
    setOpen(true);
    const id = owner.current.begin();
    if (!id) return;
    setPhase({ kind: "starting" });
    try {
      const device = await app.WhaleStackStartSignIn(id);
      if (!owner.current.owns(id)) {
        void app.WhaleStackCancelSignIn(id).catch(() => undefined);
        return;
      }
      setPhase({ kind: "waiting", device });
      const view = await app.WhaleStackFinishSignIn(device.device);
      if (!owner.current.release(id)) return;
      setPhase({ kind: "idle" });
      setOpen(false);
      refresh();
      void view;
      window.dispatchEvent(new CustomEvent("orca:whalestack-signed-in"));
    } catch (err) {
      if (!owner.current.release(id)) return;
      setPhase({ kind: "failed", message: err instanceof Error ? err.message : String(err) });
    }
  }, [refresh]);

  useEffect(() => {
    if (status.disabled) return;
    const openAccount = () => {
      if (status.signedIn) setOpen(true);
      else void startSignIn();
    };
    window.addEventListener("orca:open-account", openAccount);
    return () => window.removeEventListener("orca:open-account", openAccount);
  }, [status.disabled, status.signedIn, startSignIn]);

  if (status.disabled) return null;
  const label = status.signedIn
    ? status.name || status.email || t("account.signedIn")
    : phase.kind === "waiting" || phase.kind === "starting"
      ? t("account.waiting")
      : t("account.signIn");

  return (
    <div className="account-capsule-wrap" ref={rootRef}>
      <button
        type="button"
        className={`account-capsule${status.signedIn ? " is-signed-in" : ""}${phase.kind === "waiting" ? " is-waiting" : ""}`}
        onClick={() => (status.signedIn ? setOpen((v) => !v) : void startSignIn())}
        aria-label={label}
        title={status.signedIn ? `${t("account.signedIn")}：${status.email || status.name || ""}` : t("account.signInHint")}
        aria-haspopup="dialog"
        aria-expanded={open}
      >
        {phase.kind === "waiting" ? <Loader2 size={13} className="account-capsule__spin" /> : <UserRound size={13} strokeWidth={2.1} />}
        <span className="account-capsule__label">{label}</span>
        {status.signedIn && <span className="account-capsule__dot" aria-hidden="true" />}
      </button>
      <MotionMenu>{open && (
        <div className="account-popover" role="dialog" aria-label={t("account.signInTitle")}>
          {status.signedIn ? (
            <>
              <div className="account-popover__head">
                <span className="account-popover__avatar"><UserRound size={16} /></span>
                <div className="account-popover__identity">
                  <div className="account-popover__name" title={label}>{label}</div>
                  {status.name && status.email && <div className="account-popover__email" title={status.email}>{status.email}</div>}
                </div>
              </div>
              {status.models && status.models.length > 0 && (
                <div className="account-popover__models">
                  <div className="account-popover__caption">{t("account.models")}</div>
                  <div className="account-popover__chips">
                    {status.models.slice(0, 8).map((model) => <span key={model} className="account-popover__chip" title={model}>{model}</span>)}
                  </div>
                </div>
              )}
              <button
                type="button"
                className="account-popover__secondary"
                onClick={() => void refreshModels()}
                disabled={refreshing || signingOut}
              >
                <RefreshCw size={12} className={refreshing ? "account-capsule__spin" : undefined} />
                {t("account.refreshModels")}
              </button>
              <button
                type="button"
                className="account-popover__secondary"
                onClick={() => {
                  setOpen(false);
                  window.dispatchEvent(new CustomEvent("orca:open-settings", { detail: "providers" }));
                }}
              >
                {t("account.openSettings")}
              </button>
              <button type="button" className="account-popover__secondary" disabled={signingOut}
                title={t("account.signOutHint")} onClick={() => setConfirmSignOut(true)}>
                <LogOut size={12} /> {t("account.signOut")}
              </button>
              {confirmSignOut && <div className="account-popover__body">
                <div className="account-popover__caption">{t("account.signOutConfirm")}</div>
                <p className="account-popover__hint">{t("account.signOutHint")}</p>
                <div className="account-popover__row">
                  <button type="button" className="account-popover__text" disabled={signingOut} onClick={() => void signOut()}>
                    {signingOut ? t("account.signingOut") : t("account.signOut")}
                  </button>
                  <button type="button" className="account-popover__text" disabled={signingOut} onClick={() => setConfirmSignOut(false)}>{t("account.cancel")}</button>
                </div>
              </div>}
              {signOutError && <div className="account-popover__error" role="alert">{signOutError}</div>}
            </>
          ) : phase.kind === "waiting" || phase.kind === "starting" ? (
            <div className="account-popover__body">
              <div className="account-popover__caption">{t("account.waitingTitle")}</div>
              <div className="account-code">{phase.kind === "waiting" ? phase.device.code : <Loader2 size={16} className="account-capsule__spin" />}</div>
              <p className="account-popover__hint">{t("account.waitingHint")}</p>
              <div className="account-popover__row">
                {phase.kind === "waiting" && <button type="button" className="account-popover__text account-popover__link" onClick={() => {
                  const id = owner.current.id;
                  void app.WhaleStackReopenSignIn(phase.device.device).catch((err) => {
                    if (!id || !owner.current.owns(id)) return;
                    cancelSignIn();
                    setOpen(true);
                    setPhase({ kind: "failed", message: String(err) });
                  });
                }}>
                  <ExternalLink size={12} /> {t("account.reopen")}
                </button>}
                <button type="button" className="account-popover__text" onClick={cancelSignIn}>
                  {t("account.cancel")}
                </button>
              </div>
            </div>
          ) : (
            <div className="account-popover__body">
              <div className="account-popover__caption">{t("account.browserTitle")}</div>
              <p className="account-popover__hint">{t("account.browserHint")}</p>
              {phase.kind === "failed" && <div className="account-popover__error">{phase.message}</div>}
              <button type="button" className="account-popover__primary" onClick={() => void startSignIn()}>
                {t("account.openBrowser")}
              </button>
            </div>
          )}
        </div>
      )}</MotionMenu>
    </div>
  );
}
