# O.R.C.A. Desktop 4.0.0 Verification

- Tested provider drafts with synthetic addresses, credentials and accounts. Checked filtered selection, explicit model IDs, unlisted existing IDs, reordering, cancellation and isolation between sources.
- Desktop gateway tests use controlled HTTP servers for tool responses, persisted model selection, failure, cancellation, rollback and conversation ownership.
- Frontend checks cover both existing layouts in English and Chinese, inline completion, model menus, background commands, unavailable services and small windows. Browser tests use a simulated desktop bridge, not real accounts.
- Reproduce with `go test ./...` in the root and desktop modules, then generate bindings and run `npm run test:all` and `npm run build` in desktop/frontend. With Edge and Playwright available, run `npm run test:studio-browser` and `node scripts/test-studio-dist.cjs`.
- These tests do not establish availability of a particular gateway, performance parity with any other product or persistence of background processes across application exit.

See the [build checklist](../build/desktop-v4.0.0.md) and [release notes](../releases/desktop-v4.0.0.md).
