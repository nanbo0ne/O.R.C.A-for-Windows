import React from "react";
import { createRoot } from "react-dom/client";
import { AccountCapsule } from "../../src/components/AccountCapsule";
import { LocaleProvider } from "../../src/lib/i18n";
import "../../src/styles.css";

const fixture = {
  signedIn: true,
  signouts: [] as { id: string; resolve: () => void; reject: (error: Error) => void }[],
  statuses: [] as ((value: unknown) => void)[],
  delayStatus: false,
};
Object.assign(window, {
  whaleSignOutFixture: fixture,
  go: { main: { App: {
    WhaleStackStatus: () => fixture.delayStatus
      ? new Promise((resolve) => fixture.statuses.push(resolve))
      : Promise.resolve({ signedIn: fixture.signedIn, name: "Synthetic account", models: ["synthetic-model"] }),
    WhaleStackRefreshModels: async () => ({}),
    WhaleStackSignOut: (id: string) => new Promise<void>((resolve, reject) => fixture.signouts.push({ id, resolve: () => { fixture.signedIn = false; resolve(); }, reject })),
    WhaleStackCancelSignIn: async () => {},
  } } },
});
createRoot(document.getElementById("root")!).render(<LocaleProvider><AccountCapsule /></LocaleProvider>);
