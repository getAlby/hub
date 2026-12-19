# Greenlight backend for Alby Hub

A Core Lightning node on Blockstream's infrastructure. A VLS signer (the signer that holds the keys) on your
Alby Hub. The two communicate over mTLS (an encrypted connection where both
sides prove their identity with certificates) — Blockstream runs the node, your hub
holds the keys.

## Why Greenlight for Alby Hub?

Greenlight is the only backend where the node lives in the cloud but the keys
stay local. Every other backend bundles both together:

| | Node | Keys |
|---|---|---|
| LND | Self-hosted | Self-hosted |
| LDK | Embedded | Embedded |
| CLN | Self-hosted | Self-hosted |
| Bark | Cloud | Cloud (custodial) |
| **Greenlight** | **Cloud** | **Local** |

You get CLN core features such as keysend, without managing
disk or node uptime yourself. **BOLT12 receive is currently blocked on Greenlight:** the hosted node can create BOLT12 offers and pay external offers, but an incoming BOLT12 payment never settles because Greenlight's server-side `gl-plugin` panics in its `invoice_payment` hook — see [Blockstream/greenlight#793](https://github.com/Blockstream/greenlight/issues/793). BOLT11 receive and send work normally.

BOLT12 is the Lightning standard for payment offers, and keysend is a payment sent without an invoice. If you lack inbound
liquidity, meaning the capacity to receive payments, Blockstream's Lightning
Service Provider (LSP) can open a channel just in time, when a payment
arrives. This uses the LSPS2 protocol and is called JIT/LSPS2. Channels can
also be opened or closed manually. If the platform disappears tomorrow, the
same 32-byte seed that runs your signer boots a standalone CLN node — no
vendor lock-in.

## Setup (two paths)

**Product path** — the hub wizard registers a new node from a 12-word mnemonic,
extracts credentials, and starts the signer under supervision.

**Preconfigured path** — point the hub at existing credentials and a node URI.
Setting either environment path selects this mode even when the Hub has a
mnemonic; `GREENLIGHT_CONNECT_ONLY=true` makes the choice explicit:

```sh
LN_BACKEND_TYPE=GREENLIGHT
GREENLIGHT_CONNECT_ONLY=true
GREENLIGHT_CREDS_PATH=/path/to/greenlight-creds
GREENLIGHT_NODE_URI=gl1<node_id>.nodes.gl.blckstrm.com:443
```

## Requirements

- `glcli` (Greenlight's command-line tool) **>= 0.1.3** built from https://github.com/Blockstream/greenlight
  (`cargo install --git https://github.com/Blockstream/greenlight gl-cli --locked`).
  The hub checks for `signer run --backup-path` at signer start and refuses
  an older glcli with a clear error. crates.io `gl-cli 0.1.1` is too old.
- No Python: device credentials are extracted in Go (`creds.go`).

## Fund-safety behaviour

- Every BOLT11 invoice is validated in Go before it reaches the node/signer
  (network, signature, payment secret, var_onion, unknown required feature
  bits, expiry, amount). A malformed invoice once froze a live testnet node
  when the VLS signer rejected it, so such invoices are never forwarded.
- Every unary gRPC call (a single request with a single response) has a deadline (30 s default, 3 min for pay/keysend), so a call cannot hang forever.
- Pay/keysend errors are classified: only a node-side failure with no
  pending/complete attempt marks a payment failed. Transport errors,
  timeouts and anything else return `lnclient.ErrPaymentPending`. The hub
  keeps the payment pending (budget stays reserved), rather than marking it
  failed while it might still succeed, and the reconciler
  (`payments.go`) polls `ListPays` until it is final, then emits
  `nwc_lnclient_payment_sent` / `_failed`. On startup the last 7 days of node
  payments are replayed (this is idempotent in the hub).
- Keysends are labelled so they can be reconciled even though CLN derives
  its own preimage. The hub remaps the recorded hash.
- The incoming invoice cursor is persisted only after publish, so a replay
  is harmless and a skip is impossible. Keysends recorded as invoices
  without bolt11 are still credited.
- JIT (LSPS2) receives credit what the node actually received; the LSP skim
  is reported as the fee, as on LDK. Amounts above inbound liquidity that
  the LSP refuses (for example below its minimum) fail with a clear error
  instead of producing an unpayable invoice.
- Secrets: the mnemonic is stored encrypted in the hub config DB (same as
  LDK). In mnemonic setup, `hsm_secret` (the seed file the signer reads) is written at unlock and
  shredded on lock or clean stop, so the unencrypted seed does not stay on disk; a leftover from a crash is shredded on the next start. All glcli output is sanitized. The data dir is
  forced to 0700 and its files to 0600, so only the owner can read them.

## Parity with LDK and inherent gaps

| Area | LDK | Greenlight |
|---|---|---|
| Node alias | yes (startup config) | **no**: the hosted node's alias is generated at startup; CLN rejects `setconfig alias` as a non-dynamic option, and Greenlight's scheduler/`glcli` expose no alias field |
| Pay / keysend result | sync, plus events | sync, plus reconciler events (regtest verified) |
| BOLT12 offers | create + pay (`pay_bolt12_offer`, testing command) | native CLN: create + pay; **Alby Hub: create + pay via normal Send/API; receive blocked by [Greenlight #793](https://github.com/Blockstream/greenlight/issues/793)** |
| Payment received / sent notifications | yes | yes |
| Hold invoices | yes | **no**: hosted nodes run no plugins |
| sign_message | yes | **no**: intentionally blocked by the Greenlight signer (GL#739, by design); older node stacks wedged on it |
| Channel ready/closed notifications | yes | **yes**, by polling: GL leaves Subscribe* unimplemented, so the hub polls channel state |
| Open channel manually | yes | yes (`FundChannel`/`Close`; peer must be reachable from Blockstream infra) |
| ResetRouter | yes | not applicable (the node owns the graph) |
| Node availability | local | depends on Blockstream; a frozen node needs their restart |
| Backup | seed + VSS | mnemonic in encrypted DB; `backup.json` SCB once channels exist; `.bkp` encrypted by the Hub |
| Closed channels in list | dropped | hidden once all on-chain outputs are resolved; own force-close funds shown as pending |
| Custom node commands | some | `resolve-payment`, `pay_bolt12_offer` |

## BOLT12 offers and payments

**Known blocker — receive:** a BOLT12 offer created on Greenlight can be shared and paid by an external client, but the Greenlight-hosted node will not settle the incoming BOLT12 payment until [Blockstream/greenlight#793](https://github.com/Blockstream/greenlight/issues/793) is fixed. BOLT12 offer creation and outbound payment work.

The normal Send screen/API accepts `lno1...` offers through the transaction service and records pending/settled rows. The Debug Tools command remains available for diagnostics:

```sh
pay_bolt12_offer --offer lno1... --amount 1000000 --payer_note "test"
```

- `amount` is in millisats and is required for amountless offers. Omit it when the offer already fixes the amount.
- Greenlight calls `fetchinvoice`, decodes the returned BOLT12 invoice to get the payment hash, pays it with `xpay`, and verifies `sha256(preimage) == payment_hash`.
- The command accepts offers (`lno1...`) only; raw BOLT12 invoices (`lni1...`) are rejected to match LDK.
- The offer issuer must be reachable through onion messaging. A self-offer can fail even though the node is capable.
- The command is a diagnostic path and is not recorded in Hub transaction history; use the normal Send path for a recorded payment.

## Backups and exit strategy

The signer writes `backup.json` when channels exist. The hub `.bkp` includes
it. If Blockstream's cloud goes away, you can move to a standalone CLN node.
`hsm_secret` gives that node the same identity. `backup.json` is converted with
`glcli signer convert-backup --format cln` into an SCB (static channel
backup), a record of the channels that CLN can recover from. The SCB is then
recovered with `lightning-cli recoverchannel`. This is regtest verified: the
node id stays the same, and funds are recovered once the peer force-closes,
which it does not do on its own. A migrate-out script automates this end to
end, but it is not included in this branch. Greenlight's own `glcli scheduler export`
(channels stay open) is documented upstream but untested: the regtest
testserver does not implement it.

[ARCHITECTURE.md](ARCHITECTURE.md) covers the integration design.
[GREENLIGHT_PROJECT.md](../../docs/greenlight/GREENLIGHT_PROJECT.md) covers the project, verification, and open questions.


## Channel management

Manual channel open/close use the hosted node's `FundChannel` / `Close`
RPCs (same as the CLN backend). Verified on the local `gl-testserver`
regtest bench. Signet/testnet require the peer to be reachable from
Blockstream's infrastructure (local `127.0.0.1` peers will not work on
hosted nodes).
