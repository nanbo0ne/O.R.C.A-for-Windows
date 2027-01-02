# O.R.C.A. Desktop 4.0.5 Verification

Windows, isolated WebView2 profiles, release source based on desktop-v4.0.4. The live tests used the deployed lens-main (Muse-Glimmer-1.5-30B) through the OpenAI-compatible gateway, not recorded model responses. No private sessions, live credentials or third-party submissions were used in the test pages.

## Live checks

| Scenario | Result and evidence |
| --- | --- |
| Baidu home page appearance | Pass twice. Two image-bearing requests per run, including fresh verification. The summary identified the search area, layout and color. No click. |
| IANA navigation | Pass. One observed link click to Reserved Domains, checking destination and title. |
| IANA HTTP status registry | Pass. Matched 103, Early Hints and RFC 8297 against page text. |
| Python tutorial | Pass using the numeric prefix to locate the sequence, checking the last five numbers against page text. A broad keyword search previously timed out. |
| Click, scrolling, filtering, canvas | Pass. Trusted fixture events matched the expected controls and randomized canvas target. |
| Chinese form | Pass. One approved POST, one stored registration and matching receipt. |
| Forward across pages | Pass. Randomized notice and recipient matched in the simulated inbox, exactly one approved POST and one stored message. |
| Folded workspace | Pass. Search and confirmation; separately, drag then download a server attachment. One GET, approved local path, 70/70 bytes, SHA-256 matched. |
| Length recovery | Pass twice. Deliberately limited the first post-submit verification to 8 tokens on the real server. Retry changed xhigh to high. One POST and one exact receipt, no duplicate. |

The public checks read pages in fresh profiles. All writes used isolated synthetic sites. A separate Go tutorial attempt returned WebView2 error 9 and is not a pass. A client-side HTML download attribute without normal navigation was cancelled in an exploratory run; the verified download is an HTTP attachment via a normal link. No navigation policy was relaxed. Public websites, language, latency and model behavior can change. This is not a claim that all sites work.

## Regression coverage

- Synthetic stream tests cover length without usage, repeated cutoffs, bounded retries at 24,576 / 32,768 / 49,152, discarded partial answers and no replay of native actions. Other stop reasons do not raise the budget.
- Native WebView2 tests cover long Chinese text lookup, denied and approved transfers, cancellation, timeout and network failures. Browser service tests cover protected screenshots, consent and stale observations.
- Frontend tests cover localized errors. Provider tests cover supported effort levels. The signed payload, manifests and both download sources have separate release checks.
- These results are Windows-specific. Cross-platform builds do not establish manual acceptance on other devices.
