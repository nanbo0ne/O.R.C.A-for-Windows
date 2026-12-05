"""Offline static contracts for the release's disposable Windows NSIS job.

Run with Python 3 and PyYAML. No network, installer, or registry access.
"""

import pathlib
import re
import unittest

import yaml


ROOT = pathlib.Path(__file__).resolve().parents[1]
WORKFLOW = ROOT / ".github/workflows/release-desktop.yml"
DOC = yaml.load(WORKFLOW.read_text(encoding="utf-8"), Loader=yaml.BaseLoader)
JOBS = DOC["jobs"]
SCRIPTS = [
    "desktop-upgrade-lib.ps1",
    "set-desktop-upgrade-gate.ps1",
    "resolve-desktop-upgrade-candidate.ps1",
    "run-desktop-upgrade-regression.ps1",
    "desktop-upgrade-shell-probe.ps1",
    "finalize-desktop-upgrade-evidence.ps1",
    "test-desktop-upgrade-contract.ps1",
]


class UpgradeWorkflowContract(unittest.TestCase):
    def test_build_exposes_validated_version_gate(self):
        build = JOBS["build"]
        self.assertEqual(
            build["outputs"]["upgrade_required"],
            "${{ steps.upgrade-gate.outputs.required }}",
        )
        steps = build["steps"]
        gate = next(s for s in steps if s.get("id") == "upgrade-gate")
        self.assertEqual(gate["shell"], "pwsh")
        self.assertEqual(gate["run"], "./scripts/set-desktop-upgrade-gate.ps1")
        self.assertEqual(gate["env"]["QA_RESOLVED_VERSION"], "${{ steps.ver.outputs.version }}")
        self.assertLess(steps.index(next(s for s in steps if s.get("id") == "ver")), steps.index(gate))

    def test_version_specific_job_can_be_skipped(self):
        job = JOBS["nsis-upgrade-3020"]
        self.assertEqual(job["needs"], "build")
        self.assertEqual(job["if"], "needs.build.outputs.upgrade_required == 'true'")
        self.assertEqual(job["runs-on"], "windows-latest")
        self.assertEqual(job["permissions"], {"contents": "read", "actions": "read"})

    def test_publish_condition_matches_fail_closed_contract(self):
        publish = JOBS["publish"]
        self.assertEqual(publish["needs"], ["build", "nsis-upgrade-3020"])
        actual = re.sub(r"\s+", "", publish["if"])
        expected = """${{ !cancelled() && needs.build.result == 'success' &&
            (needs.build.outputs.upgrade_required == 'false' ||
             (needs.build.outputs.upgrade_required == 'true' && needs.nsis-upgrade-3020.result == 'success')) }}"""
        self.assertEqual(actual, re.sub(r"\s+", "", expected))
        # PowerShell contract exhaustively exercises missing/failed/skipped states.

    def test_same_run_immutable_download(self):
        steps = JOBS["nsis-upgrade-3020"]["steps"]
        resolve = next(s for s in steps if s.get("id") == "candidate")
        self.assertEqual(resolve["run"], "./scripts/resolve-desktop-upgrade-candidate.ps1 -SameRun")
        download = next(s for s in steps if s.get("uses", "").startswith("actions/download-artifact@"))
        self.assertEqual(download["with"]["artifact-ids"], "${{ steps.candidate.outputs.artifact_id }}")
        self.assertEqual(download["with"]["run-id"], "${{ github.run_id }}")
        self.assertNotIn("name", download["with"])
        self.assertEqual(download["with"]["path"], "${{ steps.qa-paths.outputs.qa_root }}\\candidate")

    def test_qa_paths_are_initialized_at_step_runtime(self):
        job = JOBS["nsis-upgrade-3020"]
        self.assertNotIn("QA_ROOT", job["env"])
        self.assertNotIn("runner.", str(job["env"]))
        first = job["steps"][0]
        self.assertEqual(first["id"], "qa-paths")
        self.assertIn("Join-Path $env:RUNNER_TEMP", first["run"])
        self.assertIn('"QA_ROOT=$root" >> $env:GITHUB_ENV', first["run"])
        self.assertIn('"qa_root=$root" >> $env:GITHUB_OUTPUT', first["run"])
        self.assertNotIn("${{", first["run"])

    def test_failure_evidence_is_always_required(self):
        steps = JOBS["nsis-upgrade-3020"]["steps"]
        finalizer = next(s for s in steps if s.get("run") == "./scripts/finalize-desktop-upgrade-evidence.ps1")
        upload = next(s for s in steps if s.get("uses", "").startswith("actions/upload-artifact@"))
        self.assertEqual(finalizer["if"], "always()")
        self.assertEqual(upload["if"], "always()")
        self.assertEqual(upload["with"]["if-no-files-found"], "error")
        self.assertEqual(upload["with"]["path"], "${{ steps.qa-paths.outputs.qa_root }}\\evidence\\*.json")
        self.assertLess(steps.index(finalizer), steps.index(upload))
        self.assertFalse(any("continue-on-error" in s for s in steps))

    def test_no_global_firewall_or_runner_control_block(self):
        source = (ROOT / "scripts/run-desktop-upgrade-regression.ps1").read_text()
        calls = [line for line in source.splitlines() if "New-NetFirewallRule " in line]
        self.assertEqual(len(calls), 1)
        self.assertIn("-Program $program", calls[0])
        self.assertIn("$program = Get-QAChild $Path $root", source)
        self.assertNotRegex(source, r"(?i)Set-NetFirewallProfile|Disable-NetAdapter|route\s+delete|netsh")
        self.assertIn("guestOutboundBlocked = $false", source)

    def test_nsis_is_real_and_baseline_precedes_upgrade(self):
        source = (ROOT / "scripts/run-desktop-upgrade-regression.ps1").read_text()
        old = source.index('Invoke-OwnedProcess $oldInstaller "/S /D=$installDir"')
        check = source.index("Assert-Installed '3.0.19' $oldHashes")
        new = source.index("Invoke-OwnedProcess $candidateInstaller '/S'")
        self.assertLess(old, check)
        self.assertLess(check, new)
        self.assertIn('Invoke-OwnedProcess $copy "/S _?=$installDir"', source)
        for digest in (
            "069204d34e498340281659542ba09b5031090dca9718476caf7e4cda58076059",
            "6530eecd9d25485744ef3ba3c7bb0f156535eba6562847b3dbd4e964526883f9",
        ):
            self.assertIn(digest, source)

    def test_scripts_and_workflow_have_no_private_literals(self):
        texts = [WORKFLOW.read_text(encoding="utf-8")]
        texts.extend((ROOT / "scripts" / name).read_text(encoding="utf-8") for name in SCRIPTS)
        texts.append((ROOT / "scripts/desktop-upgrade-regression.md").read_text(encoding="utf-8"))
        for text in texts:
            self.assertNotRegex(text, r"(?i)[a-z]:[\\/]Users[\\/](?!RUNNER)[^\\/\s]+")
            self.assertNotRegex(text, r"(?i)[a-z]:[\\/]AI-|orcaqa\d+|https?://[^\s'\"]*aichat")
            self.assertNotRegex(text, r"\b(?:ghp_|github_pat_|sk-)[A-Za-z0-9_]{16,}")

    def test_existing_four_second_preflight_threshold_is_retained(self):
        source = (ROOT / "desktop/installer_process_windows_test.go").read_text(encoding="utf-8")
        self.assertIn('if elapsed := run(t, probe, "", 0); elapsed >= 4*time.Second {', source)
        self.assertIn("no-process end-to-end preflight exceeded 4s", source)
        native = next(s for s in JOBS["build"]["steps"] if s.get("name") == "Test native desktop")
        self.assertIn("go test ./... -count=1 -p=1", native["run"])

    def test_nsis_registration_and_shortcut_contract(self):
        source = (ROOT / "desktop/build/windows/installer/project.nsi").read_text(encoding="utf-8")
        self.assertIn('"InstallLocation" "$INSTDIR"', source)
        self.assertIn('"DisplayIcon" "$INSTDIR\\${PRODUCT_EXECUTABLE}"', source)
        self.assertIn(r'"UninstallString" "$\"$INSTDIR\uninstall.exe$\""', source)
        self.assertIn(r'"QuietUninstallString" "$\"$INSTDIR\uninstall.exe$\" /S"', source)
        runner = (ROOT / "scripts/run-desktop-upgrade-regression.ps1").read_text()
        self.assertIn("Assert-QARegistration $record $installDir $Version", runner)
        self.assertIn("Assert-QAShortcut $shortcut $expectedTarget", runner)
        self.assertIn("RegistryValueOptions]::DoNotExpandEnvironmentNames", runner)
        self.assertIn("Get-QAFailureDiagnostic $_ $checkpoint", runner)
        self.assertNotIn("$evidence['error'] = $_", runner)

    def test_publish_keeps_draft_and_canary_separation(self):
        steps = JOBS["publish"]["steps"]
        draft = next(s for s in steps if s.get("name") == "Publish draft GitHub release")
        self.assertIn("--draft", draft["run"])
        self.assertEqual(draft["if"], "steps.ver.outputs.channel != 'canary'")


if __name__ == "__main__":
    unittest.main(verbosity=2)
