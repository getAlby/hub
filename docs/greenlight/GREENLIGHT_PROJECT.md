# Greenlight on Alby Hub

**Status:** project document for the Greenlight backend. It is the single project reference for PR #2788 and replaces the previous `OPEN-QUESTIONS.md`.

**Code:** PR [getAlby/hub#2788](https://github.com/getAlby/hub/pull/2788), branch `clean/greenlight`, implementation head `05b20c8a`.

**Known blocker (2026-12-18): BOLT12 receive.** Greenlight's hosted `gl-plugin` panics in `on_invoice_payment` when the BOLT12 invoice has `bolt11: None`; the incoming HTLC stays pending and the invoice remains unpaid. BOLT12 offer creation and outbound offer payment work. Tracked upstream at [Blockstream/greenlight#793](https://github.com/Blockstream/greenlight/issues/793).

## 1. What this is

Greenlight is a new Alby Hub backend. The Core Lightning node runs on Blockstream infrastructure, while the VLS signer (the local signer, which signs with the spending keys) and the spending keys stay on the user's Hub. No other Alby Hub backend separates the node from the keys in this way:

| Backend | Node | Keys |
|---|---|---|
| LDK | Embedded in the Hub | Embedded in the Hub |
| Self-hosted CLN | User machine | User machine |
| Greenlight | Blockstream | User machine |

The backend is opt-in and Linux-only. It is enabled with `GREENLIGHT_ENABLED=true` and is not active on an existing Hub unless the user selects it.

The code is ready for review. This document aims to:

- Make the project understandable end to end.
- State what is actually implemented.
- Separate platform limits from design choices.
- List the decisions still needed from Alby and Blockstream.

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

How to read the diagram:

- **NWC** (Nostr Wallet Connect, defined in NIP-47) lets apps control the Hub wallet.
- The Hub talks to the hosted node over **gRPC**, a way for one program to call functions on another program over the network. The connection uses **mTLS** (mutual TLS), where both sides present certificates.
- `glcli` is Greenlight's command-line tool. The Hub runs it as `glcli signer run` to run the local signer.
- `hsm_secret` is the seed file that the signer reads.

The hosted node owns the network graph, channels, chain following, fee estimation, and the node identity. The local signer owns the spending authority. A hosted node cannot spend without the signer.

Setup supports two paths:

1. The Hub wizard generates a mnemonic, or the user imports one. The Hub derives the seed, registers the node, extracts device credentials, and starts the supervised signer.
2. The Hub is pointed at existing Greenlight credentials and a node URI. `GREENLIGHT_CONNECT_ONLY=true` selects this path explicitly.

## 3. What was built

| Area | Delivered |
|---|---|
| Backend | 22 Go implementation files in `lnclient/greenlight`, 7,774 lines |
| Contract | All 36 `LNClient` methods compile |
| Setup and recovery | Mnemonic registration, operator-supplied developer certificate, credential extraction, recovery, preconfigured mode |
| Signer | Supervised `glcli signer run`, health checks, 15-second respawn, SIGTERM to SIGKILL, orphan reaping, seed shredding on stop in mnemonic setup |
| Payments | BOLT11 pay (BOLT11 is the standard Lightning invoice), keysend (a payment sent without an invoice), pending-payment tracking and reconciliation, verified preimages |
| Invoices | BOLT11 invoices, LNURL hash invoices, private-channel route hints, LSPS2 JIT receive (just-in-time: a channel is opened on the fly to receive a payment) |
| BOLT12 | Offer creation, BOLT12 receive flow (blocked by Greenlight #793), and normal BOLT12 offer payment through the Send UI/API and transaction history (decode, `fetchinvoice`, `xpay`, preimage verification, pending hash persistence) |
| Channels | List, open, close, update, peers, lock-in monitoring, reconnect of private-channel peers |
| On-chain | Address generation, balance, transactions, withdraw, redemption |
| Health | Node watchdog, signer status, degraded boot, health events |
| Backup and exit | Hub `.bkp` integration, `backup.json`, SCB (static channel backup) migration path |
| Tests | Greenlight BOLT12 unit tests, transaction-service offer payment tests, and existing backend/regression suites |
| Frontend | Greenlight setup card and setup form, Node settings with JIT controls, node/JIT info, Sign Message hidden, BOLT12 send flow matching the BOLT11 confirm/success screens |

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
| BOLT12 offer creation and receive | Creation works; **receive blocked by [Greenlight #793](https://github.com/Blockstream/greenlight/issues/793)** |
| BOLT12 offer payment | Working through the normal Send/API transaction path; recorded in transaction history. The `pay_bolt12_offer` testing command remains |
| Raw BOLT12 invoice payment | Not exposed in the Hub |
| Hold invoices | Not supported |
| `sign_message` | Not supported by design |
| JIT / LSPS2 | Working |
| On-chain and channels | Working |
| Payment notifications | `payment_received`, `payment_sent` |
| Hold-accepted notification | Not supported |
| NIP-47 methods | 10, versus 14 on LDK |
| NIP-47 notifications | 2, versus 3 on LDK |

Native Greenlight/CLN supports BOLT12 through `offer`, `fetchinvoice`, and `xpay`. The Hub wires that into the normal payment service: `SendPaymentSync` detects `lno1...`, `DecodeOffer` validates it, `PayOfferSync` fetches and pays the invoice, and the transaction service records pending/settled rows with the payment hash. Offer creation remains amountless; raw `lni1...` invoice payment and NWC BOLT12 methods are not exposed. The testing command remains available for diagnostics. **Inbound BOLT12 settle is blocked by [Blockstream/greenlight#793](https://github.com/Blockstream/greenlight/issues/793)** until the hosted `gl-plugin` handles BOLT12 invoices.

## 5. Safety, hardening, and operational behavior

- Every BOLT11 invoice is validated in Go before it reaches the node. This matters because the VLS signer rejects some malformed invoices, and a rejected signing request has been observed to freeze the hosted node. For BOLT12, the offer is validated in Go, the fetched invoice is checked with the node's decode call before payment, and the amount must match the requested amount.
- Every unary gRPC call (a single request with a single response) has a deadline. This matters because a remote node can wedge, and a call without a deadline would hang the calling part of the Hub forever. BOLT12 `fetchinvoice` has a 45-second bound; timeout and unreachable-issuer failures return without paying.
- BOLT12 pending payments persist the payment hash learned from `fetchinvoice`, so the reconciler can match the final result instead of losing the payment. Ambiguous `xpay` outcomes remain pending and are not marked failed.
- A payment with an unknown outcome stays pending instead of being marked failed. This matters because the node may still be retrying, and releasing the budget could let the payment succeed after the Hub marked it failed, which can mean a double payment or a budget overspend. The reconciler polls the node and publishes the final result.
- A payment is only reported successful when `SHA-256(preimage) == payment_hash`. The preimage is the proof of payment, so a reported success without a valid proof is not marked settled.
- Keysends record the preimage and payment hash returned by CLN, because CLN derives its own keysend preimage.
- JIT invoices credit what the node actually received and report the LSP skim as the fee.
- The mnemonic is encrypted in the Hub config database. In mnemonic setup, `hsm_secret` is written at unlock and shredded on lock or clean stop; a leftover from a crash is shredded on the next start.
- The signer data directory is forced to `0700` and its files to `0600`, so only the owner can read them. This matters because `glcli` writes `credentials.gfs` world-readable, and that file holds the device key.
- A dead signer is restarted. A frozen hosted node produces a degraded Hub state instead of refusing to start, so a frozen node does not lock the user out of their own Hub.
- The signer log is the only node-side log visible to the Hub. The hosted lightningd log stays with Blockstream.
- In mnemonic setup, `GREENLIGHT_GLCLI_SHA256` is required, and the `glcli` hash is checked before any provisioning command runs and before the signer starts. This matters because `glcli` reads the plaintext `hsm_secret`, so a replaced binary must be refused.
- Scheduler registration, recovery, and wake commands use contexts. A hung `glcli` cannot block startup, stop, or setup forever.
- A failed backend launch or failed Nostr start stops the signer and cleans up signer state.
- NWC does not advertise `sign_message` or the hold-invoice methods for Greenlight. If an app calls one of them anyway:
  - The Hub checks the app's permissions first.
  - Without that permission, the call is rejected with `RESTRICTED`.
  - With that permission, `sign_message` and `make_hold_invoice` reach the backend stub, which returns a clear "not supported" error.
  - `settle_hold_invoice` and `cancel_hold_invoice` first look up an accepted hold invoice and return `NOT_FOUND` when there is none, which is the normal case because Greenlight cannot create hold invoices.
- Unknown NWC method names are rejected with `ERROR_NOT_IMPLEMENTED`.

## 6. Verification

### Current branch

The current branch has been checked with:

```text
go test ./... -count=1                 pass
go test -race ./lnclient/greenlight \
  -run 'TestPayBOLT12Offer|TestPayOfferSync|TestCoverage_CustomNodeCommands' pass
go build ./...                         pass
```

The Greenlight package includes tests for BOLT12 offer decoding, payment, command validation, fetchinvoice failure without payment, amount matching, preimage verification, JIT, payment reconciliation, signer lifecycle, backups, and recent regression cases. The transaction service adds tests for BOLT12 settlement and pending-hash persistence.

The current frontend source builds with `tsc` and Vite. It includes the BOLT12 send screen and uses the standard BOLT11 confirm and success screens.

### Previous mainnet evidence

An earlier build, from commit `ef7cd8f2`, was exercised on mainnet with real funds. That evidence includes:

- Node registration, signer startup, and graceful stop/start
- On-chain funding and channel opening through an LSP
- BOLT11 receive and pay
- Keysend send and receive
- App budget enforcement and isolated app accounting
- On-chain withdrawal
- Backup and restore with a working channel after restore
- Signer kill replacement and Hub orphan reaping
- Manual LSPS1 channel purchase and channel close

This evidence is historical. It has not been fully re-run on the current head. The current head has passed the automated suite and build checks. On 2026-12-17 the running `alby2` build made two live BOLT12 offer payments on mainnet (10 sats each) to public offers; both settled with matching SHA-256(preimage) payment proofs. On 2026-12-18, manual and automated attempts to pay Greenlight-created BOLT12 offers failed at the issuer: the incoming HTLC reached the node but stayed pending; the live issuer log showed `bolt11: None, bolt12: Some(...)` and the `gl-plugin` `invoice_payment` hook panicked. This is upstream [Blockstream/greenlight#793](https://github.com/Blockstream/greenlight/issues/793); BOLT12 receive is not working on Greenlight until it is fixed.

### Testnet results (2026-12-31)

These results were checked on testnet3 using the Alby Hub UI.

**Works:**
- Opening channels to public testnet peers.
- Lightning payments in both directions between two Greenlight hubs.
- Linking an Alby account and receiving payments to a sub-wallet's Lightning address.
- Paying an external BOLT12 offer created by an LDK node.
- App connections.
- Sending and receiving on-chain payments.
- Restoring from the recovery phrase: the node, channels and balances return. Sub-wallets, apps and the Alby link do not return, as expected.
- Exporting and importing the migration file. You need to sign in to Alby again afterwards.

**Fixed during testing:**
- Channel-opening fee rate: the Hub uses a mempool fee estimate and falls back to the node's fee rate if that estimate is unavailable.
- Private-channel route hints in invoices.
- Testnet peer names.
- Backup page wording specific to Greenlight.

**Still blocked upstream:**
- Receiving BOLT12 payments ([Blockstream/greenlight#793](https://github.com/Blockstream/greenlight/issues/793)). The receiving node holds the payment without settling it.
- Hold invoices ([Blockstream/greenlight#794](https://github.com/Blockstream/greenlight/issues/794)).
- Message signing. The Greenlight signer does not sign arbitrary messages.

**Not testable on testnet:**
- Opening channels through LSPS1 or LSPS2. There are no LSPs on testnet; these were tested on mainnet.

## 7. Open questions and decisions

These are the items that are truly open. Section 8 lists the known limitations, including deliberate design choices, and one behavior that is supported.

### Blockstream

1. **Hold invoices:** Can hosted nodes expose a hold hook through `cln-grpc` or the gl-plugin, specifically `HtlcAccepted` or `SubscribeHtlcEvents`, with the hold plugin enabled? This is the main parity gap with LDK and self-hosted CLN.
2. **Partner certificates and onboarding:** What controlled path should replace developer certificates and manual `glcli` installation? A reusable developer certificate must not be embedded in official builds or CI artifacts because it can be extracted and abused. Can Blockstream issue partner-managed certificates, or provide a controlled registration service with an auditable issuance and rotation process?
3. **`glcli` distribution:** Is there a supported way to ship or install the signer, with an official binary distribution channel and reproducible SHA-256 hashes? In mnemonic setup, the Hub requires the hash.
4. **Maintenance and SLA:** Who maintains the backend long term, and what response applies to a frozen node, certificate rotation, and provider incidents?
5. **Scheduler export:** Can `glcli scheduler export` be tested and documented for a one-step, no-force-close move to self-hosted CLN? The current SCB path (convert `backup.json` to an SCB, then recover) is a force-close recovery path, not a live-channel export.
6. **JIT final CLTV:** Confirm that `min_final_cltv` 34 for Hub-built LSPS2 invoices is the intended Greenlight value and not an accidental deviation from the node's own invoice policy.

### Alby

1. **Opt-in acceptance:** Is Greenlight acceptable as an experimental backend behind `GREENLIGHT_ENABLED=true`?
2. **Review and merge:** Can review start with payment safety, signer lifecycle, JIT, and backup paths, and is the merge order acceptable?
3. **Product onboarding:** Which official onboarding path should replace developer certificates and manual `glcli` installation?
4. **BOLT12 scope:** Confirm that the current normal BOLT12 offer payment path and amountless offer receive flow are acceptable, and whether NWC BOLT12 methods or raw `lni1...` invoice payment should be added later.

### Follow-up engineering

1. Live receive validation with an external payer.
2. NWC BOLT12 offer methods, if Alby wants them, and raw `lni1...` invoice payment.
3. Hold invoices after Blockstream exposes a hold hook.
4. Full-node export with channels open, if `scheduler export` is supported.
5. Any follow-up needed after the JIT CLTV confirmation.

## 8. Known limitations, non-goals, and supported behavior

| Item | Classification | Reason |
|---|---|---|
| Hold invoices | Platform gap | No hold hook in the hosted node API |
| `sign_message` | Design choice | Greenlight signer intentionally blocks it |
| Raw BOLT12 invoice payment | Integration gap | Hub handles `lno1...` offers through `fetchinvoice`; raw `lni1...` payment is not exposed |
| BOLT12 NWC methods | Scope gap | Normal Send/API path is wired; dedicated NWC BOLT12 methods are not added |
| BOLT12 fixed-amount offer creation | Scope gap | `MakeOffer` creates amountless offers; payer chooses the amount |
| VSS | Design choice | LDK-specific backup service; Greenlight uses SCB and `backup.json` |
| Hosted signet | Not a gap | Request is for provider support, not a code defect |
| Node alias | Platform limitation | Hosted alias is generated at startup |
| Channel ready/closed notifications | Supported by polling | Hosted `Subscribe*` streams are not used. The hub polls channel state and publishes `nwc_channel_ready` and `nwc_channel_closed` |
| Full-node export | Look-ahead | `scheduler export` is not tested here |

## 9. Path to official integration

1. Blockstream contacts Alby officially and commits to a partner relationship and long-term maintenance.
2. Alby and Blockstream agree on partner certificates, `glcli` distribution, and support responsibilities.
3. Alby reviews the backend and merges it behind `GREENLIGHT_ENABLED=true`.
4. Follow-up work adds hold invoices, full-node export, and any agreed NWC BOLT12 or raw-invoice follow-ups as platform support becomes available.

The merge does not depend on hold invoices, full-node export, or NWC BOLT12. Those are clearly scoped follow-ups. The merge does depend on agreement about official support, certificates, and `glcli` distribution for a frictionless user experience.
