# O.R.C.A. Desktop 3.0.23 Verification

Pre-release Windows validation with synthetic inputs: 2,784 core and 1,019
desktop top-level tests passed (38 and 24 skipped respectively). Ten browser
UI suites passed 1,578 checks. Native WebView2 validation covered conversation
switching, approval, click count, pointer visibility and manual takeover.
External login and CAPTCHA flows were not tested. Four pre-existing desktop
unsafe.Pointer vet diagnostics remain. These tests do not replace the
multi-platform release workflow or package signature checks.
