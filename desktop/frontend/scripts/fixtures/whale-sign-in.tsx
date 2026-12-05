import React from "react";
import { createRoot } from "react-dom/client";
import { AccountCapsule } from "../../src/components/AccountCapsule";
import { LocaleProvider } from "../../src/lib/i18n";
import "../../src/styles.css";

const state = {
  starts: [] as { id: string; resolve: (value: unknown) => void; reject: (error: Error) => void }[],
  finishes: [] as { device: string; resolve: (value: unknown) => void }[],
  cancels: [] as string[],
  reopens: [] as string[],
};
Object.assign(window, {
  whaleFixture: state,
  go: { main: { App: {
    WhaleStackStatus: async () => ({ signedIn: false }),
    WhaleStackStartSignIn: (id: string) => new Promise((resolve, reject) => state.starts.push({ id, resolve, reject })),
    WhaleStackFinishSignIn: (device: string) => new Promise((resolve) => state.finishes.push({ device, resolve })),
    WhaleStackCancelSignIn: async (id: string) => { state.cancels.push(id); },
    WhaleStackReopenSignIn: async (device: string) => { state.reopens.push(device); },
  } } },
});
createRoot(document.getElementById("root")!).render(<LocaleProvider><AccountCapsule /></LocaleProvider>);
