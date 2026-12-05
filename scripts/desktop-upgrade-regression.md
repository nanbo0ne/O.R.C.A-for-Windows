# Same-run NSIS 3.0.19 to 3.0.20 acceptance

The existing `release-desktop.yml` build resolves the release version and emits
`upgrade_required`. The dedicated GitHub-hosted Windows job consumes the current
run's `dist-windows-amd64` artifact after the build matrix succeeds. It validates
repository, commit, run, attempt, artifact ID and digest before use. File hashes
in this same-run mode are measured evidence, not independently supplied pins.

All 3.0.20 versions, including canary/prerelease builds with numeric PE version
3.0.20, require the test. Other valid versions skip the job and can publish.
An absent version output is not a skip authorization. For 3.0.20 a missing,
failed, skipped or cancelled test cannot authorize publication. Existing signing,
environment approval, stable draft and non-public canary behavior are unchanged.

The test actually runs the pinned official 3.0.19 NSIS installer, checks installed
hashes against the pinned ZIP, upgrades with the candidate NSIS installer, then
uninstalls, reinstalls and uninstalls again. ZIP extraction is comparison only.
It checks registration, payload hashes, shortcut targets and synthetic data
retention. It never launches the app or uses real accounts. The existing 4-second
no-process end-to-end installer preflight threshold is not changed; process
watchdogs here bound whole installer runs and do not replace that threshold.

Only disposable GitHub-hosted Windows X64 runners are allowed. The harness uses
fresh owned paths and snapshots/restores guest shell mappings. Preinstalled
WebView2 and active Windows Firewall are required. Firewall changes are limited
to exact owned installer/app/runtime/uninstaller program paths, never the Actions
agent or whole guest. These rules do not inherit to arbitrary child executables;
this is not a guarantee of whole-process-tree network isolation. No production
login, browser authorization or billing test is performed here.

`result.json`, `provenance.json` and `completion.json` are uploaded on failure as
well as success. The finalizer rejects incomplete results; absence of real NSIS
results produces a failure record, never a synthetic success. A forcibly killed
job may not upload anything; missing evidence is not a pass.

Offline checks (no installer execution, network requests or registry writes):

```powershell
pwsh -NoProfile -File scripts/test-desktop-upgrade-contract.ps1
python scripts/test_desktop_upgrade_workflow.py
```

The Python static check requires PyYAML. Contract fixtures are synthetic validator
inputs, not records of an actual installation. Real NSIS acceptance must be read
from a subsequently triggered CI run. Local contract success cannot replace it.
