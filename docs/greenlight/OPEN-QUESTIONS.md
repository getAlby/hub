# Greenlight backend — open questions

Current for PR #2788 (`clean/greenlight`). This file tracks only decisions still needed from Alby and Blockstream. Known limitations live in [`lnclient/greenlight/README.md`](../../lnclient/greenlight/README.md) and are not repeated here.

## Alby

1. **Opt-in backend:** Is Greenlight acceptable as an opt-in experimental backend behind `GREENLIGHT_ENABLED=true`?
2. **Onboarding:** Can Alby and Blockstream provide partner-managed Greenlight certificates so users do not upload developer certificates or install `glcli` themselves?
3. **Review and merge:** Can review start with the payment-safety paths, and is the merge order for the backend, setup UI, JIT, and backup changes acceptable?

## Blockstream (@cdecker)

1. **Hold invoices:** Can hosted nodes expose `HtlcAccepted` (or `SubscribeHtlcEvents` through `cln-grpc`/`gl-plugin`)? This is the main parity gap with LDK/CLN.
2. **Signer integration:** Is supervising `glcli signer run` with a health check, SIGTERM→SIGKILL, and orphan reaping the expected integration model?
3. **glcli distribution:** Can there be an official binary distribution channel with reproducible SHA-256 hashes for each release? The Hub pins the hash.
4. **Maintenance/SLA:** Who maintains the backend long-term, and what support applies to frozen nodes and certificate rotation?

## Look ahead — BOLT12 offer payment

**Current state (Alby Hub Greenlight integration):** The hosted Greenlight/CLN node natively supports BOLT12 offer creation and payment (`offer`, `fetchinvoice`, and `xpay` over `cln-grpc`). Alby Hub's Greenlight integration exposes creation, receive, and a testing-only Debug Tools command (`pay_bolt12_offer`). It has no normal payment path or transaction-history integration. This is a Hub integration gap, not a Greenlight or CLN capability gap.

**Future work:** wire the existing Greenlight BOLT12 primitives into the normal Hub payment path for offers and raw BOLT12 invoices, including amount and fee handling, transaction-history recording, and an end-to-end test against an onion-message-capable issuer. The testing command is not a substitute for that work.

## Look ahead — Greenlight full-node export

**For @cdecker:** Can we offer a one-step, no-force-close move from Greenlight to self-hosted CLN using `scheduler export`?

- Does the export contain the full CLN database, not only the signer backup?
- Is it supported for Alby Hub-managed nodes and `gl-cli` 0.1.3?
- What CLN and PostgreSQL versions, and what restore steps, are required?
- Is a consistent snapshot possible without permanently disabling the Greenlight node, or is export migration-only?
- How should pending HTLCs, interrupted exports, and decryption with the seed be handled?
- Can it be tested on signet/testnet before mainnet?

**Important:** export is one-way and disables the hosted node. It is a migration feature, not a routine backup.
