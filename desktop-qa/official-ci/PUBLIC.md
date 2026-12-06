# Official binary Windows UI preflight

This QA harness downloads pinned public release ZIPs. It does not build or patch
the product. A push to `codex/official-windows-ui-qa` runs only version3.0.20
preflight: native window/input/screen checks and Chinese startup UI, no device
authorization and no model prompt. Other branches do not trigger this workflow.

Manual dispatch supports `preflight`, `browser`, `login`, and `agent`. Start with preflight.
The additional `contract` stage uses the same pinned formal EXE but all device
and catalog responses are synthetic in the disposable VM. Its proxy has no
upstream forwarding branch. It needs no account or public key, sends no model
request, and cannot establish production login. Do not count it as live login.
Its 3.0.20 case may capture one actual formal-client request containing only
synthetic content and return an intentional local error. Only byte counts and
digests are exported; the body is private and deleted, and no inference occurs.
The browser stage only verifies a public challenge, cancels the pending login,
and exits. It never approves an account or sends a model prompt.

In that stage, the disposable hosted user's Edge is first initialized at
about:blank with a private profile policy, RemoteDebuggingAllowed and loopback
CDP. The official EXE's system URL action then opens its own authorization URL
in that browser. This is preinitialized default-Edge reuse, not a claim of a
cold default-browser launch. The driver only projects the CDP page URL in memory;
query values are never public receipts. An owned opaque CONNECT proxy permits
only the login host and rejects model/other hosts. It does not decrypt TLS or
claim visibility into server response bodies. No personal machine policy changes.
A hosted runner without an interactive input desktop reports a failure instead
of substituting headless browser or DOM actions. Installation success alone is
not UI evidence. No current hosted UI result is asserted by this source package.

Login stage uses the same isolated Edge. Only the router catalog connection is
TLS-inspected using a one-hour certificate in the disposable VM's machine trust
store (private key in its test user's store). The proxy forwards only exact GET /v1/models with a bearer header,
validates the upstream public TLS certificate normally, forbids redirects,
request bodies and all other paths/methods, and exports counts only. Login TLS
stays opaque. This is an explicit QA transport difference, not native end-to-end
TLS evidence. Cleanup removes the certificate and its private file. No prompts
are sent by login stage. Agent stage starts catalog-only and enables only the
exact chat-completions route after the signed model/budget control. It permits
at most three model POSTs, requires the expected relay model ID, and buffers
responses. This is not streaming timing or performance evidence. The budget
previously reserved from full context. That is NOT an actual input quote.
Real model POST forwarding is now disabled until a local exact-count and
per-request settlement transport is attached. A signed GO cannot bypass this.
The offline `contract` stage remains functional and has no upstream forwarding.
GO requires a fresh generation, model identity, explicit deadline, context,
at most three requests, at most 128 output tokens and at most 0.01 CNY.
The proxy rechecks the authenticated catalog before each model request and
refuses identity changes or an expired deadline. These are QA-only controls,
not production controller changes. Old controls lacking these fields fail closed.

Push defaults are enforced twice: workflow expressions and `resolve-context.ps1`.
The latter uses QA_RUN_ID with GITHUB_RUN_ID fallback; absent/malformed run IDs,
unsupported events and push branches are refused. Manual login/agent stages
require an ephemeral RSA public key; private keys and account configuration stay
with the local operator, outside this publishable file set.

## Manual-stage protocol

The real EXE login button starts a new device request and its normal default
browser action. The driver observes the expected HTTPS origin and matching
one-time code in the EXE/browser. It never types a password. It uploads only an
authenticated encrypted challenge; no unencrypted code, cookie or token.

The local operator decrypts and approves through their existing authorized
account workflow. A signed `identity` control carries only a challenge-salted
hash of the approved account's expected UI label. CI compares it to visible
account elements without writing the label or user ID to receipts.

`agent` additionally waits for a signed `go` bound to repository, run ID,
attempt, version, challenge and expiry. The signal specifies the observed model
label, generation and operator-approved budget. One synthetic file task is sent;
read_file must be explicitly approved once, its output checked, and the final
product matched. A signed `settled` control conveys only numeric reconciled
results. The UI then signs out. These controls do not constitute a server-side
spend limit. No retrying model request or automatic model change is implemented.

The default Edge page observation, external device approval, Agent outcome,
settlement and logout are separate evidence fields. External approval does not
prove a human submitted the browser's login form.

## Public artifacts

Only explicit files under the run's public receipt directory and an encrypted
challenge are uploaded. No raw UI, screenshots, chat text, profiles, credentials,
private host instructions or local filesystem paths belong in public artifacts.
Challenge retention is one day. Private runtime files are deleted during cleanup;
forced runner cancellation additionally relies on disposal of the hosted VM.

Local tests are offline and synthetic, not product login or inference evidence:

```powershell
python -m unittest discover -s desktop-qa/official-ci -p 'test_*.py' -v
pwsh -NoProfile -File desktop-qa/official-ci/test-context.ps1
```

`publish-files.json` is the exact review/staging allowlist. Internal host tooling,
operator documentation, generated binaries and local verification records are
intentionally ignored and must not be included by broad directory staging.

## Synthetic multi-turn acceptance

`contract` on formal 3.0.20 matches a unique complete user prompt in its actual
outgoing JSON. It rejects unrelated background requests, emits one scripted
`read_file` call, requires real UI approval, and checks the next actual HTTP
body's tool-call ID, arguments and synthetic file return before emitting final
JSON. The UI must display that final product and sign out. This tests the real
EXE and tool executor, not model intelligence, billing, or real account login.
Receipts contain hashes/counts only; raw requests can be exported only through
the optional ephemeral public-key envelope. The test uses disposable runner
Edge and a disposable TLS proxy, never the personal browser.

## Per-request Broker

`broker-contract` executes the formal EXE against the scripted peer while an
external local operator processes encrypted request/result artifacts. It tests
the exact same one-use rendezvous as `broker`, without SSH or production egress.
`broker` cannot use the legacy GO. It requires an authenticated new device
challenge, salted account UI identity, and an individually signed AND encrypted
permit for each original body hash, prepared wire hash, offer, ordinal and run.
Only the prepared bytes are forwarded, with one read_file schema and <=128 output
tokens. The complete system/history is retained. No next response is released
to the EXE before a matching encrypted settlement acknowledgement arrives.
All offers/results/permits are encrypted to one-run keys; no raw conversation,
credential, SSH identity, or private parent window is an artifact/input.
Real permits are generated locally only after live account/hash/count/budget
checks and an explicit local parent window. CI independently rechecks the
authenticated catalog generation before dispatch. Missing generation refuses.
This is not atomic server-side budget enforcement or a performance test.
