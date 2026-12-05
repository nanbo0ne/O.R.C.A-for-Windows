import { app } from "./bridge";

let pending: Promise<void> | undefined;
let generation = 0;
export function resetWhaleCatalogSync() {
  generation++;
  pending = undefined;
}
export function syncWhaleCatalog() {
  const owner = generation;
  return pending ??= app.WhaleStackRefreshModels()
    .then(() => { if (owner === generation) window.dispatchEvent(new Event("orca:whalestack-models")); })
    .finally(() => { if (owner === generation) pending = undefined; });
}
