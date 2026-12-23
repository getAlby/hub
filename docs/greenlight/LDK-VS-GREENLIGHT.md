# Alby Hub: LDK vs Greenlight, code-level comparison

Snapshot: 2026-12-14. This compares the official Alby Hub LDK backend with our Greenlight backend on branch `clean/greenlight` (PR #2788). It is based on the source in this repository, not on marketing claims or README summaries.

**Update 2026-12-18:** BOLT12 receive on Greenlight is blocked by [Blockstream/greenlight#793](https://github.com/Blockstream/greenlight/issues/793). Offer creation and outbound offer payment work; the normal Send path now covers `lno1...` offers. Any “receive” row below refers to the Hub wiring and is not a working Greenlight receive path until the upstream `gl-plugin` fix ships.

## Verdict in one paragraph

LDK is the official, embedded-node backend and implements the full 36-method `LNClient` contract. Greenlight compiles the same 36-method contract, but four methods are explicit unsupported stubs (the three hold-invoice methods and `sign_message`) and two are intentional no-ops (`ResetRouter` and `UpdateLastWalletSyncRequest`). The remaining 30 Greenlight methods are implemented. The important platform distinction is that native Greenlight/CLN can create and pay BOLT12 offers, but the Alby Hub Greenlight integration exposes creation, outbound offer payment, and receive plumbing; receive is blocked by Greenlight #793, and the outbound normal Send path is covered elsewhere in this repo. LDK also has BOLT12 offer creation, and its existing `pay_bolt12_offer` testing command can pay an offer, but the normal LDK Hub path is BOLT11-only.

## Terms used here

| Term | Meaning in this document |
|---|---|
| LDK | The official Alby Hub backend built on `ldk-node`. Embedded node, embedded keys. |
| Greenlight | Blockstream's hosted Core Lightning node. The node runs in the cloud, while the VLS signer and keys stay with the Hub. |
| Native Greenlight/CLN | What the hosted Core Lightning node itself can do through `cln-grpc`. |
| Hub integration | What Alby Hub exposes through `LNClient`, the API, the UI, and NWC. This is more restrictive than the native node. |
| `LNClient` | The Go interface every Alby Hub backend must implement. Defined at [`lnclient/models.go:61`](../../lnclient/models.go#L61). |

## 1. What is official and what is our build

| Aspect | Official LDK backend | Our Greenlight build |
|---|---|---|
| Source | [`lnclient/ldk`](../../lnclient/ldk) | [`lnclient/greenlight`](../../lnclient/greenlight) |
| Relationship to upstream | Upstream code. `git diff upstream/master -- lnclient/ldk` is empty in this snapshot. | New backend added on branch `clean/greenlight`. Not merged upstream. |
| Release status | Default Alby Hub backend. | Opt-in experimental backend behind `GREENLIGHT_ENABLED=true`; PR #2788 open. |
| Node location | Embedded in the Hub process. | Hosted Core Lightning node on Blockstream infrastructure. |
| Key location | Embedded in the Hub process. | Local VLS signer and mnemonic in the Hub. The hosted node cannot sign without the local signer. |
| Chain data | Configured in the Hub. | Hosted node owns chain data and the network graph. |
| Build snapshot | Upstream master at `e3c431f6` in this repo. | Branch `clean/greenlight` at `6fd7692d`; implementation head `6b2dbfe0`, which adds the `pay_bolt12_offer` testing command; live label `v1.24.8-greenlight.rc4`. |
| Support expectation | Official upstream support. | Our code, pending Alby review. Treat it as experimental until merged. |

## 2. The shared contract

Both backends satisfy the same `LNClient` interface. The interface has exactly 36 methods.

The shared Hub layers are not backend-specific:

- API and HTTP routes: `api/`, `http/`
- Transaction persistence and reconciliation: `transactions/`
- NWC/NIP-47 handling
- Shared wallet, receive, send, channel, backup, and setup screens
- Shared LSPS2/JIT domain concepts

The backend implementations differ in how they satisfy the contract, not in the contract itself.

## 3. Capability matrix by product area

| Area | Official LDK | Our Greenlight build | Notes |
|---|---|---|---|
| Node and keys | Embedded node and keys | Hosted node and local signer | Greenlight requires a running local signer. LDK does not. |
| Node identity | Configurable alias | Hosted alias generated at startup | Greenlight has no alias-setting path. |
| BOLT11 receive | Yes | Yes | Both support normal invoices. |
| BOLT11 pay | Yes | Yes | Both use BOLT11 at the Hub payment boundary. |
| Keysend | Yes | Yes | Greenlight records the CLN-derived preimage and payment hash. |
| BOLT12 offer create | Yes | Yes | Both implement `MakeOffer`. |
| BOLT12 offer receive | Yes | **Blocked** | Hub receive plumbing exists, but Greenlight's hosted `gl-plugin` fails on BOLT12 `invoice_payment` ([#793](https://github.com/Blockstream/greenlight/issues/793)). |
| BOLT12 offer pay | Testing command only, offers only | Native CLN supports it; the normal Send/API path pays offers through the transaction service; `pay_bolt12_offer` remains | See section 8. |
| Raw BOLT12 invoice pay | Not exposed in normal Hub payment path | Native CLN supports it; Hub integration does not expose it | Do not confuse native capability with Hub integration. |
| Hold invoices | Yes | No | Greenlight returns explicit errors because hosted nodes have no plugin hook. |
| JIT / LSPS2 receive | Yes | Yes | Both use Hub-side JIT logic. Greenlight also supports its own LSPS2 client path. |
| On-chain receive and send | Yes | Yes | Greenlight uses the hosted node wallet and channel records. |
| Channel open, close, update | Yes | Yes | Greenlight peers must be reachable from Blockstream infrastructure. |
| Peer connect, list, disconnect | Yes | Yes | Greenlight can only reach peers visible to the hosted node. |
| Network graph | Yes | Yes | Greenlight queries `ListNodes` and `ListChannels` from the hosted node. |
| Node logs | Hub application logs | Local signer log tail | The hosted lightningd log stays on Blockstream infrastructure. |
| Sign arbitrary message | Yes | No | The Greenlight signer intentionally blocks it. |
| Payment notifications | Yes | Yes | Both expose `payment_received` and `payment_sent`. |
| Channel ready/closed notifications | Yes | Yes, by polling | Hosted `Subscribe*` streams are not used. The hub polls channel state and publishes `nwc_channel_ready` and `nwc_channel_closed`. |
| Backup and restore | Seed plus VSS/SCB | Mnemonic, `backup.json`, encrypted `.bkp` | Greenlight's `.bkp` includes signer data when present. |
| Full-node export | Not applicable | Look-ahead item | Upstream `scheduler export` is untested here; the SCB/force-close recovery path is described in the [README](../../lnclient/greenlight/README.md). |
| Health monitoring | Local node status and events | Watchdog plus signer health | Greenlight serves a cached status so a frozen hosted node does not hang the API. |
| Alias and chain-source settings | Yes | Alias no; chain source is hosted | JIT/node settings are exposed; alias is not. |
| Node availability | Local process | Blockstream infrastructure | A frozen hosted node needs Blockstream to restart it. |

## 4. All 36 `LNClient` methods, 1:1

Status key:

- **Full** means the method is implemented and usable.
- **Partial** means the method works but has a documented scope limit.
- **Stub** means it returns a clear unsupported error.
- **No-op** means it returns successfully but does nothing.

| # | Method | LDK | Greenlight | Difference / note |
|---:|---|---|---|---|
| 1 | `SendPaymentSync` | Full, BOLT11 | Full, BOLT11 | Greenlight validates BOLT11 locally and calls `cln.Xpay`; it does not accept BOLT12 here. |
| 2 | `SendKeysend` | Full | Full | Greenlight reports the actual CLN preimage and hash. |
| 3 | `GetPubkey` | Full | Full | Both read the node identity. |
| 4 | `GetInfo` | Full | Full | Greenlight reads `Getinfo`; block hash is empty. |
| 5 | `MakeInvoice` | Full | Full | Both support JIT/LSPS2. Greenlight adds route hints for private channels. |
| 6 | `MakeHoldInvoice` | Full | Stub | Greenlight: “hold invoices are not supported”. |
| 7 | `SettleHoldInvoice` | Full | Stub | Same unsupported hold-invoice path. |
| 8 | `CancelHoldInvoice` | Full | Stub | Same unsupported hold-invoice path. |
| 9 | `LookupInvoice` | Full | Full | Greenlight uses `ListInvoices` and maps BOLT12 invoice metadata when present. |
| 10 | `ListOnchainTransactions` | Full | Full | Greenlight combines wallet and channel/on-chain views. |
| 11 | `Shutdown` | Full | Full | Greenlight stops the signer and gRPC connections. |
| 12 | `ListChannels` | Full | Full | Greenlight hides closed channels whose on-chain outputs are resolved. |
| 13 | `GetNodeConnectionInfo` | Full | Full | Greenlight selects a reachable peer address; result depends on peer visibility. |
| 14 | `GetNodeStatus` | Full, live node status | Full, cached watchdog verdict | Greenlight avoids a live `Getinfo` call that could hang when the node is frozen. |
| 15 | `ConnectPeer` | Full | Full | Greenlight peer must be reachable from Blockstream infrastructure. |
| 16 | `OpenChannel` | Full | Full | Same reachability caveat for hosted peers. |
| 17 | `CloseChannel` | Full | Full | Both support cooperative and force close. |
| 18 | `UpdateChannel` | Full | Full | Greenlight updates fees through the hosted node. |
| 19 | `DisconnectPeer` | Full | Full | Greenlight uses the hosted gRPC peer API. |
| 20 | `MakeOffer` | Full | Full | Both create a variable-amount BOLT12 offer. Native Greenlight can also pay offers through the testing-only command; the normal Hub path does not. |
| 21 | `GetNewOnchainAddress` | Full | Full | Greenlight uses `NewAddr`. |
| 22 | `GetUnusedOnchainAddress` | Full | Full | Greenlight tracks its own on-chain address state. |
| 23 | `ResetRouter` | Full, persists reset key | No-op | The hosted node owns the graph; Greenlight logs and returns nil. |
| 24 | `GetOnchainBalance` | Full | Full | Greenlight combines `ListFunds` and channel records. |
| 25 | `GetBalances` | Full | Full | Greenlight derives totals from `ListPeerChannels`; its MPP totals use the same channel totals. |
| 26 | `RedeemOnchainFunds` | Full | Full | Both return the broadcast transaction ID. |
| 27 | `ListPeers` | Full | Full | Greenlight maps connected and persisted peers from `ListPeers`. |
| 28 | `GetLogOutput` | Full, static message | Partial, local signer log only | LDK directs the user to application logs. Greenlight returns a sanitized signer log tail. |
| 29 | `SignMessage` | Full | Stub | Greenlight intentionally blocks it; the signer does not sign arbitrary messages. |
| 30 | `GetStorageDir` | Full | Full | LDK returns its workdir. Greenlight prefers signer dir, then credentials dir, then workdir. |
| 31 | `GetNetworkGraph` | Full | Full | Greenlight queries `ListNodes` and `ListChannels` on the hosted node. |
| 32 | `UpdateLastWalletSyncRequest` | Full, records timestamp | No-op | Greenlight has no local LDK wallet sync loop to signal. |
| 33 | `GetSupportedNIP47Methods` | 14 methods | 10 methods | Greenlight omits `sign_message` and the three hold-invoice methods. |
| 34 | `GetSupportedNIP47NotificationTypes` | 3 types | 2 types | Greenlight omits `hold_invoice_accepted`. |
| 35 | `GetCustomNodeCommandDefinitions` | 3 commands | 2 commands | LDK: BOLT12 offer testing, pathfinding export, channel-monitor sizes. Greenlight: `resolve-payment`, `pay_bolt12_offer`. |
| 36 | `ExecuteCustomNodeCommand` | 3 commands | 2 commands | See custom-command table below. |

### Greenlight method count

- 36 methods compile.
- 30 are functional.
- 2 are intentional no-ops: `ResetRouter`, `UpdateLastWalletSyncRequest`.
- 4 are explicit unsupported stubs: `MakeHoldInvoice`, `SettleHoldInvoice`, `CancelHoldInvoice`, `SignMessage`.

### LDK method count

- 36 methods are implemented.
- `GetLogOutput` is a static implementation that points to application logs rather than returning node log bytes.
- The LDK-specific BOLT12 offer payment method, `PayOfferSync`, is outside `LNClient`. It is used by the `pay_bolt12_offer` custom command.

## 5. Backend-specific methods outside `LNClient`

| Backend | Method | Purpose | Hub exposure |
|---|---|---|---|
| LDK | `PayOfferSync` | Pay a BOLT12 offer through `ldk-node` | `pay_bolt12_offer` testing command; not a normal API/UI path |
| LDK | `GetChainDataSource` | Report the configured chain source | About/settings support |
| LDK | `GetLiquiditySourceLsps2` | Report the LSPS2 source | JIT settings/about |
| LDK | `GetLiquiditySourceLsps2PaymentSizeRangeMsat` | Report LSPS2 payment-size range | JIT settings/about |
| LDK | `ConsumeEvent` | Consume LDK events through the shared event flow | Internal |
| Greenlight | `PayOfferSync` | Pay a BOLT12 offer through native CLN `fetchinvoice` plus `xpay` | `pay_bolt12_offer` testing command; not a normal API/UI path |
| Greenlight | `GetLiquiditySourceLsps2` | Report the plugin-selected LSPS2 peer | About page |
| Greenlight | `GetLiquiditySourceLsps2PaymentSizeRangeMsat` | Report the hosted LSPS2 range | About page |
| Greenlight | `receiveAboveInbound`, `receiveViaOwnLsps2` | LSPS2 JIT receive above inbound liquidity | `MakeInvoice` |
| Greenlight | `ResolvePaymentByHash` | Manual pending-payment reconciliation | `resolve-payment` command |
| Greenlight | Health watchdog and signer status | Detect a dead signer or frozen node | `GetNodeStatus` and health events |
| Greenlight | Provisioning and signer supervision | Mnemonic to seed, scheduler registration, signer lifecycle | Setup and startup |

## 6. Custom node commands

| LDK command | What it does | Greenlight equivalent |
|---|---|---|
| `pay_bolt12_offer` | Sends a BOLT12 offer payment through LDK. Testing only; payment is not recorded in Hub history. | `pay_bolt12_offer`: Greenlight equivalent using `FetchInvoice` plus `Xpay`; testing only, not recorded in Hub history. |
| `export_pathfinding_scores` | Exports LDK pathfinding scores. | None. |
| `list_channel_monitor_sizes` | Lists channel monitor sizes. | None. |
| None. | No LDK equivalent. | `resolve-payment` reconciles one pending payment against `ListPays`. |

## 7. NIP-47 support

### Methods

LDK advertises 14 methods:

`pay_invoice`, `pay_keysend`, `get_balance`, `get_budget`, `get_info`, `make_invoice`, `lookup_invoice`, `list_transactions`, `multi_pay_invoice`, `multi_pay_keysend`, `sign_message`, `make_hold_invoice`, `settle_hold_invoice`, `cancel_hold_invoice`.

Greenlight advertises 10 methods:

`pay_invoice`, `pay_keysend`, `get_balance`, `get_budget`, `get_info`, `make_invoice`, `lookup_invoice`, `list_transactions`, `multi_pay_invoice`, `multi_pay_keysend`.

Greenlight omits `sign_message` and the three hold-invoice methods. `pay_invoice` remains BOLT11-only in both backends.

### Notifications

| Notification | LDK | Greenlight |
|---|---|---|
| `payment_received` | Yes | Yes |
| `payment_sent` | Yes | Yes |
| `hold_invoice_accepted` | Yes | No |

## 8. BOLT12: native Greenlight vs Alby Hub integration

This distinction matters.

| Layer | BOLT12 offer create | BOLT12 offer pay | Raw BOLT12 invoice pay |
|---|---|---|---|
| Native Greenlight/CLN | Yes, `offer` | Yes, `fetchinvoice` plus `xpay` | Yes, native CLN payment primitives |
| Alby Hub with Greenlight | Yes, `MakeOffer` | Testing-only `pay_bolt12_offer` command; no normal payment path | No Hub payment path |
| Alby Hub with LDK | Yes, `MakeOffer` | Testing command `pay_bolt12_offer` | No normal Hub payment path |

The current Greenlight backend therefore has a Hub integration gap for normal payments, not a Greenlight capability gap. The testing command is documented in [`lnclient/greenlight/README.md`](../../lnclient/greenlight/README.md) and the normal-payment work remains a look-ahead item in [`docs/greenlight/GREENLIGHT_PROJECT.md`](GREENLIGHT_PROJECT.md).

## 9. Settings, operations, and support differences

| Area | Official LDK | Our Greenlight build |
|---|---|---|
| Node alias | Settable | Not settable; hosted alias is generated at startup |
| Chain source | Hub-configured | Hosted node owns chain data |
| JIT/LSPS2 | Hub settings | Hub settings; hosted LSPS2 peer is surfaced |
| Hold invoices | Supported | Unsupported (platform gap: no hold hook on hosted nodes) |
| Sign message | Supported | Blocked by the Greenlight signer |
| Node logs | Application logs | Local signer log only |
| Channel events | Native LDK events | Published by polling channel state; incoming invoice pump covers receive |
| Health model | Node status and LDK events | Watchdog plus signer supervision; cached status |
| Backup | Seed and SCB/VSS | Mnemonic, `backup.json`, encrypted `.bkp` |
| Exit path | Seed and standard LDK recovery | `.bkp` plus SCB force-close recovery; full export is a look-ahead |
| Availability | Local process | Depends on Blockstream infrastructure |
| External dependency | `ldk-node` | `glcli` 0.1.3 or newer, plus Greenlight credentials |
| Support status | Official | Our build, opt-in, pending review |

## 10. Source inventory and code size

These are direct line counts from the repository, not a proxy for quality or coverage.

| Component | Files | Lines |
|---|---:|---:|
| LDK implementation | 3 Go files (`ldk.go`, `ldk_event_broadcaster.go`, `ldk_logger.go`) | 3,209 |
| LDK tests | 2 Go test files | 512 |
| Greenlight implementation | 22 Go files | 7,774 |
| Greenlight tests | 43 Go test files | 7,440 |
| Shared `LNClient` contract | 1 interface | 36 methods |

Key Greenlight source files:

- `greenlight.go`: main `LNClient` implementation, invoices, channels, on-chain, logs, NIP-47, commands.
- `payments.go`: pending-payment tracking, reconciliation, startup replay.
- `jit.go`, `jit_settle.go`, `lsp_invoice.go`, `lsps2_client.go`: JIT/LSPS2 receive.
- `waitanyinvoice.go`, `streamincoming.go`: incoming invoice pump and keysend stream.
- `health.go`, `lifecycle.go`, `channelmonitor.go`: health, background lifecycle, channel monitoring and lock-in reconnect.
- `provision.go`, `creds.go`, `signer_linux.go`: mnemonic provisioning, credential extraction, signer supervision.
- `bolt12.go`: testing-only BOLT12 offer payment (`PayOfferSync`).
- `onchain_state.go`, `routehints.go`, `sanitize.go`, `about_info.go`, `launch.go`, `preimage.go`: supporting state and safety code.

LDK source files:

- `ldk.go`: full `LNClient` implementation.
- `ldk_event_broadcaster.go`: event bridge.
- `ldk_logger.go`: logger adapter.

## 11. What is shared, and what actually differs

### Shared

- The 36-method `LNClient` contract.
- Hub transaction and payment tracking, including `ErrPaymentPending`.
- BOLT11 invoice and payment flow.
- Keysend flow.
- BOLT12 offer creation.
- JIT/LSPS2 receive semantics.
- Channel, peer, on-chain, balance, and network-graph APIs.
- NWC plumbing and shared frontend screens.
- Recovery and backup integration points in the Hub.

### Differences that affect users

| Difference | LDK | Greenlight |
|---|---|---|
| Who runs the node | Hub host | Blockstream |
| Who holds keys | Hub host | Hub host, via local signer |
| Hold invoices | Available | Unavailable |
| Sign message | Available | Unavailable |
| BOLT12 offer pay | Testing command | Testing command; normal Hub path absent |
| Node logs | Application logs | Signer log only |
| Channel notifications | Available | Published by polling channel state |
| Node availability | Local | Provider-dependent |
| Alias | Configurable | Not configurable |
| Backup model | Seed plus SCB/VSS | Mnemonic plus `backup.json` and `.bkp` |
| Exit/migration | Standard LDK recovery | `.bkp`/SCB path; full export is unproven |

## 12. Verification basis

The comparison above was checked directly against the code:

- Interface: [`lnclient/models.go:61`](../../lnclient/models.go#L61), 36 methods.
- LDK implementation: [`lnclient/ldk/ldk.go`](../../lnclient/ldk/ldk.go), plus event and logger files.
- Greenlight implementation: [`lnclient/greenlight`](../../lnclient/greenlight).
- Greenlight capabilities and limits: [`lnclient/greenlight/README.md`](../../lnclient/greenlight/README.md) and [`lnclient/greenlight/ARCHITECTURE.md`](../../lnclient/greenlight/ARCHITECTURE.md).
- BOLT12 look-ahead: [`docs/greenlight/GREENLIGHT_PROJECT.md`](GREENLIGHT_PROJECT.md).
- Official LDK diff: `git diff upstream/master -- lnclient/ldk` is empty in this snapshot.
- Greenlight build status: branch `clean/greenlight` at the snapshot commit; live binary label `v1.24.8-greenlight.rc4`.

### Source references for the 36 methods

These are the exact implementation entry points at the snapshot. Line numbers can shift after later edits; the method names are the stable key.

| Method | LDK source | Greenlight source |
|---|---|---|
| `SendPaymentSync` | [`ldk.go:596`](../../lnclient/ldk/ldk.go#L596) | [`greenlight.go:306`](../../lnclient/greenlight/greenlight.go#L306) |
| `SendKeysend` | [`ldk.go:711`](../../lnclient/ldk/ldk.go#L711) | [`greenlight.go:378`](../../lnclient/greenlight/greenlight.go#L378) |
| `GetPubkey` | [`ldk.go:2315`](../../lnclient/ldk/ldk.go#L2315) | [`greenlight.go:447`](../../lnclient/greenlight/greenlight.go#L447) |
| `GetInfo` | [`ldk.go:989`](../../lnclient/ldk/ldk.go#L989) | [`greenlight.go:461`](../../lnclient/greenlight/greenlight.go#L461) |
| `MakeInvoice` | [`ldk.go:820`](../../lnclient/ldk/ldk.go#L820) | [`greenlight.go:477`](../../lnclient/greenlight/greenlight.go#L477) |
| `MakeHoldInvoice` | [`ldk.go:2532`](../../lnclient/ldk/ldk.go#L2532) | [`greenlight.go:648`](../../lnclient/greenlight/greenlight.go#L648) |
| `SettleHoldInvoice` | [`ldk.go:2640`](../../lnclient/ldk/ldk.go#L2640) | [`greenlight.go:652`](../../lnclient/greenlight/greenlight.go#L652) |
| `CancelHoldInvoice` | [`ldk.go:2626`](../../lnclient/ldk/ldk.go#L2626) | [`greenlight.go:656`](../../lnclient/greenlight/greenlight.go#L656) |
| `LookupInvoice` | [`ldk.go:933`](../../lnclient/ldk/ldk.go#L933) | [`greenlight.go:660`](../../lnclient/greenlight/greenlight.go#L660) |
| `ListOnchainTransactions` | [`ldk.go:938`](../../lnclient/ldk/ldk.go#L938) | [`greenlight.go:690`](../../lnclient/greenlight/greenlight.go#L690) |
| `Shutdown` | [`ldk.go:524`](../../lnclient/ldk/ldk.go#L524) | [`greenlight.go:840`](../../lnclient/greenlight/greenlight.go#L840) |
| `ListChannels` | [`ldk.go:1003`](../../lnclient/ldk/ldk.go#L1003) | [`greenlight.go:866`](../../lnclient/greenlight/greenlight.go#L866) |
| `GetNodeConnectionInfo` | [`ldk.go:1088`](../../lnclient/ldk/ldk.go#L1088) | [`greenlight.go:995`](../../lnclient/greenlight/greenlight.go#L995) |
| `GetNodeStatus` | [`ldk.go:2202`](../../lnclient/ldk/ldk.go#L2202) | [`greenlight.go:1051`](../../lnclient/greenlight/greenlight.go#L1051) |
| `ConnectPeer` | [`ldk.go:1135`](../../lnclient/ldk/ldk.go#L1135) | [`greenlight.go:1105`](../../lnclient/greenlight/greenlight.go#L1105) |
| `OpenChannel` | [`ldk.go:1168`](../../lnclient/ldk/ldk.go#L1168) | [`greenlight.go:1177`](../../lnclient/greenlight/greenlight.go#L1177) |
| `CloseChannel` | [`ldk.go:1276`](../../lnclient/ldk/ldk.go#L1276) | [`greenlight.go:1222`](../../lnclient/greenlight/greenlight.go#L1222) |
| `UpdateChannel` | [`ldk.go:1242`](../../lnclient/ldk/ldk.go#L1242) | [`greenlight.go:1248`](../../lnclient/greenlight/greenlight.go#L1248) |
| `DisconnectPeer` | [`ldk.go:2210`](../../lnclient/ldk/ldk.go#L2210) | [`greenlight.go:1271`](../../lnclient/greenlight/greenlight.go#L1271) |
| `MakeOffer` | [`ldk.go:585`](../../lnclient/ldk/ldk.go#L585) | [`greenlight.go:1293`](../../lnclient/greenlight/greenlight.go#L1293) |
| `GetNewOnchainAddress` | [`ldk.go:1294`](../../lnclient/ldk/ldk.go#L1294) | [`greenlight.go:1314`](../../lnclient/greenlight/greenlight.go#L1314) |
| `GetUnusedOnchainAddress` | [`ldk.go:1303`](../../lnclient/ldk/ldk.go#L1303) | [`onchain_state.go:98`](../../lnclient/greenlight/onchain_state.go#L98) |
| `ResetRouter` | [`ldk.go:1456`](../../lnclient/ldk/ldk.go#L1456) | [`greenlight.go:1337`](../../lnclient/greenlight/greenlight.go#L1337) |
| `GetOnchainBalance` | [`ldk.go:1316`](../../lnclient/ldk/ldk.go#L1316) | [`greenlight.go:1342`](../../lnclient/greenlight/greenlight.go#L1342) |
| `GetBalances` | [`ldk.go:2081`](../../lnclient/ldk/ldk.go#L2081) | [`greenlight.go:1451`](../../lnclient/greenlight/greenlight.go#L1451) |
| `RedeemOnchainFunds` | [`ldk.go:1419`](../../lnclient/ldk/ldk.go#L1419) | [`greenlight.go:1513`](../../lnclient/greenlight/greenlight.go#L1513) |
| `ListPeers` | [`ldk.go:1620`](../../lnclient/ldk/ldk.go#L1620) | [`greenlight.go:1571`](../../lnclient/greenlight/greenlight.go#L1571) |
| `GetLogOutput` | [`ldk.go:1676`](../../lnclient/ldk/ldk.go#L1676) | [`greenlight.go:1658`](../../lnclient/greenlight/greenlight.go#L1658) |
| `SignMessage` | [`ldk.go:1466`](../../lnclient/ldk/ldk.go#L1466) | [`greenlight.go:1692`](../../lnclient/greenlight/greenlight.go#L1692) |
| `GetStorageDir` | [`ldk.go:2126`](../../lnclient/ldk/ldk.go#L2126) | [`greenlight.go:1703`](../../lnclient/greenlight/greenlight.go#L1703) |
| `GetNetworkGraph` | [`ldk.go:1634`](../../lnclient/ldk/ldk.go#L1634) | [`greenlight.go:1721`](../../lnclient/greenlight/greenlight.go#L1721) |
| `UpdateLastWalletSyncRequest` | [`ldk.go:2214`](../../lnclient/ldk/ldk.go#L2214) | [`greenlight.go:1827`](../../lnclient/greenlight/greenlight.go#L1827) |
| `GetSupportedNIP47Methods` | [`ldk.go:2218`](../../lnclient/ldk/ldk.go#L2218) | [`greenlight.go:1830`](../../lnclient/greenlight/greenlight.go#L1830) |
| `GetSupportedNIP47NotificationTypes` | [`ldk.go:2237`](../../lnclient/ldk/ldk.go#L2237) | [`greenlight.go:1854`](../../lnclient/greenlight/greenlight.go#L1854) |
| `GetCustomNodeCommandDefinitions` | [`ldk.go:2425`](../../lnclient/ldk/ldk.go#L2425) | [`greenlight.go:1863`](../../lnclient/greenlight/greenlight.go#L1863) |
| `ExecuteCustomNodeCommand` | [`ldk.go:2458`](../../lnclient/ldk/ldk.go#L2458) | [`greenlight.go:1884`](../../lnclient/greenlight/greenlight.go#L1884) |

## Appendix A: exact `LNClient` signatures

```go
SendPaymentSync(payReq string, amountMsat *uint64) (*PayInvoiceResponse, error)
SendKeysend(amountMsat uint64, destination string, customRecords []TLVRecord, preimage string) (*PayKeysendResponse, error)
GetPubkey() string
GetInfo(ctx context.Context) (info *NodeInfo, err error)
MakeInvoice(ctx context.Context, amountMsat int64, description string, descriptionHash string, expiry int64, throughNodePubkey *string) (transaction *Transaction, err error)
MakeHoldInvoice(ctx context.Context, amountMsat int64, description string, descriptionHash string, expiry int64, paymentHash string, minCltvExpiryDelta *uint64) (transaction *Transaction, err error)
SettleHoldInvoice(ctx context.Context, preimage string) (err error)
CancelHoldInvoice(ctx context.Context, paymentHash string) (err error)
LookupInvoice(ctx context.Context, paymentHash string) (transaction *Transaction, err error)
ListOnchainTransactions(ctx context.Context) ([]OnchainTransaction, error)
Shutdown() error
ListChannels(ctx context.Context) (channels []Channel, err error)
GetNodeConnectionInfo(ctx context.Context) (nodeConnectionInfo *NodeConnectionInfo, err error)
GetNodeStatus(ctx context.Context) (nodeStatus *NodeStatus, err error)
ConnectPeer(ctx context.Context, connectPeerRequest *ConnectPeerRequest) error
OpenChannel(ctx context.Context, openChannelRequest *OpenChannelRequest) (*OpenChannelResponse, error)
CloseChannel(ctx context.Context, closeChannelRequest *CloseChannelRequest) error
UpdateChannel(ctx context.Context, updateChannelRequest *UpdateChannelRequest) error
DisconnectPeer(ctx context.Context, peerId string) error
MakeOffer(ctx context.Context, description string) (string, error)
GetNewOnchainAddress(ctx context.Context) (string, error)
GetUnusedOnchainAddress(ctx context.Context) (string, error)
ResetRouter(key string) error
GetOnchainBalance(ctx context.Context) (*OnchainBalanceResponse, error)
GetBalances(ctx context.Context, includeInactiveChannels bool) (*BalancesResponse, error)
RedeemOnchainFunds(ctx context.Context, toAddress string, amountSat uint64, feeRate *uint64, sendAll bool) (txId string, err error)
ListPeers(ctx context.Context) ([]PeerDetails, error)
GetLogOutput(ctx context.Context, maxLen int) ([]byte, error)
SignMessage(ctx context.Context, message string) (string, error)
GetStorageDir() (string, error)
GetNetworkGraph(ctx context.Context, nodeIds []string) (NetworkGraphResponse, error)
UpdateLastWalletSyncRequest()
GetSupportedNIP47Methods() []string
GetSupportedNIP47NotificationTypes() []string
GetCustomNodeCommandDefinitions() []CustomNodeCommandDef
ExecuteCustomNodeCommand(ctx context.Context, command *CustomNodeCommandRequest) (*CustomNodeCommandResponse, error)
```
