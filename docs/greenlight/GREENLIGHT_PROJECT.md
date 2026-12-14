# Greenlight on Alby Hub

**Status:** project document for the Greenlight backend. It is the single project reference for PR #2788 and replaces the previous `OPEN-QUESTIONS.md`.

**Code:** PR [getAlby/hub#2788](https://github.com/getAlby/hub/pull/2788), branch `clean/greenlight`, implementation head `6b2dbfe0`.

## 1. What this is

Greenlight is a new Alby Hub backend. The Core Lightning node runs on Blockstream infrastructure, while the VLS signer and the spending keys stay on the user's Hub. No other Alby Hub backend separates the node from the keys in this way:

| Backend | Node | Keys |
|---|---|---|
| LDK | Embedded in the Hub | Embedded in the Hub |
| Self-hosted CLN | User machine | User machine |
| Greenlight | Blockstream | User machine |

The backend is opt-in. It is enabled with `GREENLIGHT_ENABLED=true` and is not active on an existing Hub unless the user selects it.

The code is ready for review. The purpose of this document is to make the project understandable end to end, state what is actually implemented, separate platform limits from design choices, and list the decisions still needed from Alby and Blockstream.

## 2. Architecture

```text
Alby Hub UI, API and NWC
          |
          v
GreenlightService (lnclient/greenlight)
          |
          | gRPC over mTLS
          v
Hosted Core Lightning node (Blockstream)
          ^
          | signer requests
          |
Local VLS signer (glcli signer run)
          |
          v
hsm_secret while the Hub is unlocked
```

The hosted node owns the network graph, channels, chain following, fee estimation, and the node identity. The local signer owns the spending authority. A hosted node cannot spend without the signer.

Setup supports two paths:

1. A user enters a mnemonic in the Hub wizard. The Hub derives the seed, registers the node, extracts device credentials, and starts the supervised signer.
2. The Hub is pointed at existing Greenlight credentials and a node URI. `GREENLIGHT_CONNECT_ONLY=true` selects this path explicitly.

## 3. What was built

| Area | Delivered |
|---|---|
| Backend | 22 Go implementation files in `lnclient/greenlight`, about 7,774 lines |
| Contract | All 36 `LNClient` methods compile |
| Setup and recovery | Mnemonic registration, certificate upload, credential extraction, recovery, preconfigured mode |
| Signer | Supervised `glcli signer run`, health checks, 15-second respawn, SIGTERM to SIGKILL, orphan reaping, seed shredding on stop |
| Payments | BOLT11 pay, keysend, pending-payment tracking and reconciliation, verified preimages |
| Invoices | BOLT11 invoices, LNURL hash invoices, private-channel route hints, LSPS2 JIT receive |
| Channels | List, open, close, update, peers, lock-in monitoring, reconnect of private-channel peers |
| On-chain | Address generation, balance, transactions, withdraw, redemption |
| Health | Node watchdog, signer status, degraded boot, health events |
| Backup and exit | Hub `.bkp` integration, `backup.json`, SCB migration path |
| BOLT12 | Offer creation, receive flow, and a testing-only `pay_bolt12_offer` command |
| Tests | 43 test files, about 7,440 lines |
| Frontend | Greenlight setup card, certificate form, settings, health and node/JIT integration |

The backend implements the same 36-method contract; the status summary below is the user-facing view.

## 4. Current capability status

All 36 methods compile. The accurate breakdown is:

| Status | Count | Methods |
|---|---:|---|
| Functional | 30 | Payments, invoices, balances, channels, peers, on-chain, graph, setup, health, commands, and the rest of the contract |
| Intentional no-op | 2 | `ResetRouter`, `UpdateLastWalletSyncRequest` |
| Explicit unsupported stub | 4 | `MakeHoldInvoice`, `SettleHoldInvoice`, `CancelHoldInvoice`, `SignMessage` |

The four stubs are not hidden failures. They return clear errors. `SignMessage` is a design decision because the Greenlight signer intentionally does not sign arbitrary messages. The three hold-invoice methods are a platform gap.

| Capability | Greenlight state |
|---|---|
| BOLT11 pay and receive | Working |
| Keysend | Working |
| BOLT12 offer creation | Working |
| BOLT12 offer payment | Testing-only `pay_bolt12_offer` command; no normal Send screen or NWC path |
| Raw BOLT12 invoice payment | Not exposed in the Hub |
| Hold invoices | Not supported |
| `sign_message` | Not supported by design |
| JIT / LSPS2 | Working |
| On-chain and channels | Working |
| Payment notifications | `payment_received`, `payment_sent` |
| Hold-accepted notification | Not supported |
| NIP-47 methods | 10, versus 14 on LDK |
| NIP-47 notifications | 2, versus 3 on LDK |

Native Greenlight/CLN does support BOLT12 offer creation and payment through `offer`, `fetchinvoice`, and `xpay`. The gap is the normal Alby Hub payment integration, not the hosted node. The testing command uses the native path, verifies the preimage, and does not write a Hub transaction. That limitation is deliberate and matches the LDK testing command.

## 5. Safety, hardening, and operational behavior

- Every invoice is validated in Go before it reaches the node or signer.
- Every gRPC call has a deadline. BOLT12 `fetchinvoice` has a 45-second bound.
- A payment with an unknown outcome stays pending instead of being marked failed. The reconciler polls the node and publishes the final result.
- A payment is only reported successful when `SHA-256(preimage) == payment_hash`.
- Keysends record the preimage and payment hash returned by CLN, because CLN derives its own keysend preimage.
- JIT invoices credit what the node actually received and report the LSP skim as the fee.
- The mnemonic is encrypted in the Hub config database. The working `hsm_secret` exists only while the Hub is unlocked and is shredded on lock or stop.
- The signer data directory is forced to `0700` and its files to `0600`.
- A dead signer is restarted. A frozen hosted node produces a degraded Hub state instead of refusing to start.
- The signer log is the only node-side log visible to the Hub. The hosted lightningd log stays with Blockstream.
- The `glcli` binary is pinned by SHA-256, and the hash is checked before any provisioning command runs.
- Scheduler registration, recovery, and wake commands use contexts. A hung `glcli` cannot block startup, stop, or setup forever.
- A failed backend launch or failed Nostr start stops the signer and cleans up signer state.
- The NWC runtime gate rejects unsupported methods with `ERROR_NOT_IMPLEMENTED` before they reach a backend stub.

## 6. Verification

### Current branch

The current branch has been checked with:

```text
go test ./... -count=1                 pass
go test -race ./lnclient/greenlight \
  -run 'TestPayBOLT12Offer|TestPayOfferSync|TestCoverage_CustomNodeCommands' pass
go build ./...                         pass
```

The Greenlight package includes tests for the BOLT12 command, command validation, fetchinvoice failure without payment, amount caps, preimage verification, JIT, payment reconciliation, signer lifecycle, backups, and recent regression cases.

The current frontend source builds with `tsc` and Vite. The BOLT12 command is backend-only and does not change the frontend.

### Previous mainnet evidence

An earlier build, `v1.24.8+gl-ef7cd8f2`, was exercised on mainnet with real funds. That evidence includes:

- Node registration, signer startup, and graceful stop/start
- On-chain funding and channel opening through an LSP
- BOLT11 receive and pay
- Keysend send and receive
- App budget enforcement and isolated app accounting
- On-chain withdrawal
- Backup and restore with a working channel after restore
- Signer kill replacement and Hub orphan reaping
- Manual LSPS1 channel purchase and channel close

This evidence is historical. It has not been fully re-run on the current head. The current head has passed the automated suite and build checks. A live BOLT12 command payment was not executed because it requires a reachable external offer and spending real funds. Users can run their own Hub to verify independently.

## 7. Open questions and decisions

These are the items that are truly open. Known limitations that are deliberate design choices are in section 8.

### Blockstream

1. **Hold invoices:** Can hosted nodes expose a hold hook through `cln-grpc` or the gl-plugin, specifically `HtlcAccepted` or `SubscribeHtlcEvents`, with the hold plugin enabled? This is the main parity gap with LDK and self-hosted CLN.
2. **Partner certificates and onboarding:** What controlled path should replace developer certificates and manual `glcli` installation? A reusable developer certificate must not be embedded in official builds or CI artifacts because it can be extracted and abused. Can Blockstream issue partner-managed certificates, or provide a controlled registration service with an auditable issuance and rotation process?
3. **`glcli` distribution:** Is there a supported way to ship or install the signer, with an official binary distribution channel and reproducible SHA-256 hashes? The Hub pins the hash.
4. **Maintenance and SLA:** Who maintains the backend long term, and what response applies to a frozen node, certificate rotation, and provider incidents?
5. **Scheduler export:** Can `glcli scheduler export` be tested and documented for a one-step, no-force-close move to self-hosted CLN? The current SCB/`migrate-out.sh` path is a force-close recovery path, not a live-channel export.
6. **JIT final CLTV:** Confirm that `min_final_cltv` 34 for Hub-built LSPS2 invoices is the intended Greenlight value and not an accidental deviation from the node's own invoice policy.

### Alby

1. **Opt-in acceptance:** Is Greenlight acceptable as an experimental backend behind `GREENLIGHT_ENABLED=true`?
2. **Review and merge:** Can review start with payment safety, signer lifecycle, JIT, and backup paths, and is the merge order acceptable?
3. **Product onboarding:** Which official onboarding path should replace developer certificates and manual `glcli` installation?
4. **Normal BOLT12 ownership:** Who owns the follow-up that wires the existing Greenlight BOLT12 primitives into the normal payment path, transaction history, and NWC? The testing command is not a substitute for that work.

### Follow-up engineering

1. Normal BOLT12 offer payment in the Send screen and transaction history.
2. Hold invoices after Blockstream exposes a hold hook.
3. Full-node export with channels open, if `scheduler export` is supported.
4. Any follow-up needed after the JIT CLTV confirmation.

## 8. Known limitations and non-goals

| Item | Classification | Reason |
|---|---|---|
| Hold invoices | Platform gap | No hold hook in the hosted node API |
| `sign_message` | Design choice | Greenlight signer intentionally blocks it |
| Normal BOLT12 payment | Integration gap | Testing command exists; normal Hub path is not wired |
| VSS | Design choice | LDK-specific backup service; Greenlight uses SCB and `backup.json` |
| Hosted signet | Not a gap | Request is for provider support, not a code defect |
| Node alias | Platform limitation | Hosted alias is generated at startup |
| Channel ready/closed notifications | Platform limitation | Hosted `Subscribe*` streams are not used |
| Full-node export | Look-ahead | `scheduler export` is not tested here |

## 9. Path to official integration

1. Blockstream contacts Alby officially and commits to a partner relationship and long-term maintenance.
2. Alby and Blockstream agree on partner certificates, `glcli` distribution, and support responsibilities.
3. Alby reviews the backend and merges it behind `GREENLIGHT_ENABLED=true`.
4. Follow-up work adds hold invoices, normal BOLT12 payment, and full-node export as platform support becomes available.

The merge does not depend on hold invoices or normal BOLT12 payment. Both are clearly scoped follow-ups. The merge does depend on agreement about official support, certificates, and `glcli` distribution for a frictionless user experience.
