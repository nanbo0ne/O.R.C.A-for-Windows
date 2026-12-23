# O.R.C.A. Desktop 3.0.26 Release Runbook

1. Verify the source commit on main, release metadata and tests. Dispatch Release desktop on main with channel stable and tag desktop-v3.0.26. Never promote a portable QA executable or reuse its profile.
2. Use SignPath when configured. Without it, require the documented manual publisher-signature exception. Minisign is required either way.
3. Check the draft target, CI tests, seven platform packages, checksum list, signatures and signed latest.json. Verify the Windows installer and portable build agree on their embedded executable.
4. Publish the reviewed draft, mirror the same bytes to the versioned path, then switch the stable manifest and signature together. Check both public sources and site links. Preserve the previous version and signed manifest for rollback.

For native Windows browser checks build the frontend, then run `scripts/test-browser-pointer.ps1 -WithUI`. The test executable needs the same OS compatibility and DPI manifest as the shipped application for the layered pointer. Run `npm run test:workspace-dock -- <playwright-module> msedge` in desktop/frontend for the isolated tab tests.
