# Greenlight backend — open questions

Current for PR #2788 (`clean/greenlight`). This file tracks only decisions still needed from Alby and Blockstream. Known limitations live in [`lnclient/greenlight/README.md`](../../lnclient/greenlight/README.md) and are not repeated here.

## Alby

1. **Opt-in backend:** Is Greenlight acceptable as an opt-in experimental backend behind `GREENLIGHT_ENABLED=true`?
2. **LSPS1 order tracking:** After payment, can the Hub poll the LSP order, show a clear failure state, and offer a refund path instead of waiting indefinitely for a channel that may never open?
3. **Onboarding:** Can Alby and Blockstream provide partner-managed Greenlight certificates so users do not upload developer certificates or install `glcli` themselves?
4. **Review and merge:** Can review start with the payment-safety paths, and is the merge order for the backend, setup UI, JIT, and backup changes acceptable?

## Blockstream (@cdecker)

1. **Hold invoices:** Can hosted nodes expose `HtlcAccepted` (or `SubscribeHtlcEvents` through `cln-grpc`/`gl-plugin`)? This is the main parity gap with LDK/CLN.
2. **BOLT12 payment:** `cln-grpc` has no `PayOffer` RPC. Can Greenlight add it so CLN and Greenlight can pay BOLT12 offers, as LDK can?
3. **Signer integration:** Is supervising `glcli signer run` with a health check, SIGTERM→SIGKILL, and orphan reaping the expected integration model?
4. **glcli distribution:** Can there be an official binary distribution channel with reproducible SHA-256 hashes for each release? The Hub pins the hash.
5. **Maintenance/SLA:** Who maintains the backend long-term, and what support applies to frozen nodes and certificate rotation?

## Look ahead — Greenlight full-node export

**For @cdecker:** Can we offer a one-step, no-force-close move from Greenlight to self-hosted CLN using `scheduler export`?

- Does the export contain the full CLN database, not only the signer backup?
- Is it supported for Alby Hub-managed nodes and `gl-cli` 0.1.3?
- What CLN and PostgreSQL versions, and what restore steps, are required?
- Is a consistent snapshot possible without permanently disabling the Greenlight node, or is export migration-only?
- How should pending HTLCs, interrupted exports, and decryption with the seed be handled?
- Can it be tested on signet/testnet before mainnet?

**Important:** export is one-way and disables the hosted node. It is a migration feature, not a routine backup.
