# BOLT12 on Greenlight: first-principles study

**Status:** implemented on this branch, except BOLT12 receive, which is blocked upstream. This document records the analysis that led to the implementation.
**Scope:** native Greenlight/CLN, Alby Hub's LDK backend, and the current Greenlight backend.
**Question:** can Greenlight create, receive, and pay BOLT12 offers through Alby Hub as normally as BOLT11?

## Verdict

**Not yet for receiving.** Greenlight runs a hosted Core Lightning node, and CLN's BOLT12 implementation is already native: `offer`, `decode`, `fetchinvoice`, and `xpay` are exposed over `cln-grpc`, and the generated Greenlight client already contains them. The missing parts were Hub integration and one Greenlight server-side bug.

**Blocked (2026-12-18):** a BOLT12 invoice paid to a Greenlight-hosted node never settles. Greenlight's `gl-plugin` `on_invoice_payment` hook calls `invoice.bolt11.unwrap()`, but a BOLT12 invoice has `bolt11: None`; the hook panics, CLN holds the incoming HTLC pending, and the invoice stays unpaid. Tracked at [Blockstream/greenlight#793](https://github.com/Blockstream/greenlight/issues/793). BOLT12 offer creation and outbound offer payment work.

The implementation provides:

- variable-amount offer creation through `MakeOffer` → CLN `offer`,
- BOLT12 receive plumbing through the invoice pump — **blocked by Greenlight #793**, and
- a normal Hub send path for `lno1...` offers: `SendPaymentSync` detects offers, `DecodeOffer` validates them, `PayOfferSync` fetches and pays the invoice, and the transaction service records pending/settled rows with the payment hash.

The sections below are the pre-implementation analysis; they explain why the integration has this shape.

## 1. What BOLT12 actually is

BOLT11 is a one-use invoice. The recipient creates it, stores the payment hash, and the payer pays it. Alby Hub is built around that shape: decode the invoice, create a pending transaction with its hash, pay, then record the preimage.

BOLT12 separates the reusable offer from the one-use invoice:

1. **Offer (`lno1...`)** is a signed, reusable instruction. It has no payment hash and no settled amount for an amountless offer.
2. **Invoice request** is sent by the payer to the offer issuer over onion messages.
3. **Invoice (`lni1...`)** is created by the issuer for that payment. This is where the amount and payment hash are assigned.
4. **Payment** pays that invoice. The recipient records an incoming payment.

Consequences for the Hub:

- Creating an offer is not a transaction. There is nothing to put in history yet.
- Paying an offer is two steps: fetch the invoice, then pay it. The fetch can fail or time out before any money moves.
- The payment hash is learned at invoice-fetch time, not before. A pending outgoing row therefore starts without a hash and learns it later.
- Offers are reusable. Duplicate protection must be per fetched invoice/payment hash, not per offer string.
- BOLT12 needs onion-message reachability. A payment can fail because the issuer cannot be reached, even when the node and channels are healthy.

This is the whole integration problem: BOLT12 is not a longer BOLT11 string. It has a different lifecycle.

## 2. Native Greenlight/CLN

CLN v24.11 shipped BOLT12 for sending and receiving. Greenlight's generated gRPC surface already has the needed methods:

- `Offer` creates the offer. The current Greenlight backend calls it with `amount: "any"` and a description.
- `Decode` recognises `BOLT12_OFFER` and `BOLT12_INVOICE`.
- `FetchInvoice` contacts the offer issuer and returns the BOLT12 invoice.
- `Xpay` pays a BOLT11 invoice, BOLT12 invoice, or offer. The current implementation fetches the invoice first so it knows the payment hash and can verify the preimage.
- `WaitAnyInvoice`/`ListInvoices` carry both `Bolt11` and `Bolt12` fields, so incoming BOLT12 payments can reach the same invoice pump as BOLT11.
- `ListOffers` exists for offer management.

CLN's `offer` command automatically enables processing incoming invoice requests and issuing invoices. That means Greenlight does not need a separate receive service for BOLT12. The receive path is the existing invoice path with a BOLT12 invoice string.

Constraints that remain:

- Amountless offers need an amount from the payer.
- The offer issuer must be reachable over onion messages.
- A raw BOLT12 invoice (`lni1...`) is a different payment instruction from an offer. Native CLN can pay it; the current Greenlight command deliberately accepts offers only.
- Fixed-amount offers are possible natively, but Alby Hub's current `MakeOffer` API only creates variable-amount offers.

## 3. Alby Hub before this implementation

### LDK, the default backend

- `MakeOffer` creates a variable-amount offer through `Bolt12Payment().ReceiveVariableAmount`.
- Incoming payments arrive through LDK events and `ldkPaymentToTransaction`, which already has a `PaymentKindBolt12Offer` branch.
- `SendPaymentSync` is BOLT11-only: it decodes with `decodepay` and calls `Bolt11Payment()`.
- `PayOfferSync` exists but is outside the `LNClient` interface and is used only by the `pay_bolt12_offer` testing command. It has comments saying it is for testing and needs to go through the transaction service.
- `supportsBolt12` is true, so the Receive Offer UI is available.

So "LDK default" means offer creation, receive, and a testing pay command. It does not mean normal Send/API/NWC BOLT12 payment today.

### Greenlight

- `MakeOffer` calls CLN `Offer` and returns a variable-amount offer.
- Incoming BOLT12 invoices are convertible through `clnInvoiceToTransaction`, which handles `DecodeResponse_BOLT12_INVOICE`.
- `PayOfferSync` is a testing-only method in `lnclient/greenlight/bolt12.go`. It fetches the invoice, decodes it, calls `xpay`, and verifies the preimage. It does not create a transaction row.
- `SendPaymentSync` and `transactions.SendPaymentSync` are BOLT11-only.
- The frontend has `ReceiveOffer`, but no normal BOLT12 send screen.

There are also two incoming-path defects worth fixing while adding the outgoing path:

1. `clnInvoiceToTransaction` stores `Invoice: bolt11Invoice`. For a BOLT12 invoice the BOLT11 field is empty, so the transaction row loses its payment request string.
2. The `WaitAnyInvoice` fallback in `paidInvoiceTransaction` only reads `resp.Bolt11`, not `resp.Bolt12`.

## 4. The existing blueprint

The repository already contains upstream work that points to the right design:

- `origin/feat/bolt12-nwc` adds `DecodeOffer` and `PayOfferSync` to `LNClient`, adds `OfferInfo`, adds a transaction-service `PayOfferSync`, and adds NWC-321 pay/receive. It also implements `DecodeOffer`/`PayOfferSync` for self-hosted CLN.
- `origin/feat/bolt12` contains an older UI attempt with a `PayOffer` screen. That version called the backend directly and explicitly said the payment would not appear in transaction history. The current branch reverted it for that reason.

The correct move is not to resurrect the old direct-payment screen. Use the transaction-service shape from `feat/bolt12-nwc`, then port the hardened Greenlight details.

## 5. Recommended design

### A. Extend the backend contract

Add to `LNClient`:

- `DecodeOffer(ctx, offer) (*OfferInfo, error)`
- `PayOfferSync(ctx, offer, amountMsat *uint64, payerNote string) (*PayOfferResponse, error)`

Add `OfferInfo` with amount, chains, description, expiry, and an `ErrBolt12Unsupported` fallback for backends that cannot do it. Add `SupportsBolt12` to `NodeInfo`.

### B. Greenlight implementation

`DecodeOffer`:

- Call CLN `Decode`.
- Require `ItemType == BOLT12_OFFER` and `Valid`.
- Map `OfferAmountMsat`, `OfferDescription`, `OfferAbsoluteExpiry`, and `OfferChains`.
- Map chain hashes by SHA-256 of the known network names, matching the CLN backend.

`PayOfferSync`:

- Decode and validate first: expiry, network, fixed amount, and amount required for amountless offers.
- Fetch the invoice with a bounded timeout.
- Decode the fetched invoice; verify it is a BOLT12 invoice, has a payment hash, and its amount is within the requested amount.
- Pay with `Xpay`.
- Verify `SHA-256(preimage) == payment_hash`.
- Return payment hash, preimage, and fee.
- Classify transport/timeout outcomes as pending, not failed, so the reconciler can settle or fail them later.

Keep the current preimage verification. Add the offer validation that the current testing command lacks.

### C. Transaction service and normal API

Add a `PayOfferSync` transaction-service method that:

- validates amount and budget,
- creates a pending outgoing row with the offer as `PaymentRequest`,
- calls the backend,
- writes the learned `PaymentHash` before marking the row settled,
- handles `ErrPaymentPending` by leaving the row pending,
- lets the existing event handler match by payment hash instead of creating a duplicate.

Then make the normal path accept offers:

- Branch `SendPaymentSync` on `lno1` to the offer path.
- Use the existing `/api/payments/:invoice` endpoint with its existing amount field, or add a dedicated `/api/offers/pay`; do not bypass the transaction service.
- In the UI, detect `lno1` in `Send.tsx` (and in BIP21 `lightning=` values), route to a BOLT12 review screen, ask for an amount only when the offer is amountless, and show the settled transaction in history.
- Keep `ReceiveOffer`/`MakeOffer` as they are. Creating an offer should not create a transaction.

### D. Incoming BOLT12

- Store the BOLT12 invoice string in the transaction's `Invoice` field.
- Use `resp.Bolt12` in the `WaitAnyInvoice` fallback.
- Keep the `OfferId`/payer-note metadata already produced by `clnInvoiceToTransaction`.
- Test a paid BOLT12 offer through `WaitAnyInvoice`, `LookupInvoice`, and `ListTransactions`.

### E. NWC parity, after the normal path

Port the `feat/bolt12-nwc` NWC-321 `pay`/`receive` methods. That gives:

- amountless receive → BOLT12 offer,
- BOLT12 pay via BIP-321,
- payer note support,
- `SupportsBolt12` gating.

This is useful but should follow the core transaction/API path.

## 5a. Under-the-hood verification of the current branch

Code audit of the current `fix/greenlight-lockin-reconnect` branch, not a live payment test.

### What already fits

- `api.SendPayment` already accepts an amount and passes it to the transaction service. The existing `POST /api/payments/:invoice` route can carry an `lno1...` string if the transaction service branches on it.
- `validateCanPay` already enforces app scope, isolated balance, and budget. A BOLT12 payment can reuse it.
- `db.Transaction` already has the fields needed: `PaymentRequest`, `PaymentHash`, `Metadata`, `State`, `FeeReserveMsat`. No schema change is required.
- `WaitAnyInvoiceResponse` and `ListinvoicesInvoices` both carry `Bolt12`; the receive pump can see BOLT12 invoices.
- `MakeOffer`, `supportsBolt12`, and the Receive Offer UI already exist.

### Findings that must be fixed before the design is safe

1. **`markTransactionSettled` does not persist the learned payment hash.** Its update map lacks `PaymentHash` (`transactions/transactions_service.go`, `markTransactionSettled`). A BOLT12 row can be settled while its `payment_hash` stays empty. The outgoing event then cannot match it and can create a duplicate. Add `"PaymentHash": dbTransaction.PaymentHash` to the update map, as the upstream BOLT12 branch does.
2. **`ErrPaymentPending` is not handled for offers.** Greenlight's `resolvePayError` can return `ErrPaymentPending` and track the payment for reconciliation. The transaction-service BOLT12 method must leave the row pending, not mark it failed. The upstream `PayOfferSync` does not do this.
3. **A pending BOLT12 payment needs its hash before returning.** `PayOfferSync` knows the hash after `FetchInvoice` and before `Xpay`. Return that hash even when returning `ErrPaymentPending`, and persist it on the pending row. Otherwise the reconciler's sent event cannot find the row.
4. **The upstream offer-string fallback is not enough.** The upstream event handler falls back to matching a pending row by `PaymentRequest` only when the event invoice starts with `lno`. Greenlight's reconciler event uses the fetched `lni1` invoice as its `Invoice` field, so that fallback will not match. Match by a persisted payment hash instead.
5. **Incoming BOLT12 loses its request string.** `clnInvoiceToTransaction` sets `Invoice: bolt11Invoice`, which is empty for BOLT12. Store the BOLT12 invoice string (`invstring`) instead. Also read `resp.Bolt12` in the `paidInvoiceTransaction` fallback.
6. **Timeout alignment.** Greenlight allows 45 s for `fetchinvoice`, 60 s for `xpay` retries, and a 3 min outer payment timeout. A reverse proxy response timeout of 60 s can turn a valid, still-running payment into a 504. Use a proxy timeout at least as long as the payment path, or make the request return pending and let the reconciler settle it.
7. **Interface impact.** Adding `DecodeOffer`/`PayOfferSync` to `LNClient` requires all backends to compile. Upstream `feat/bolt12-nwc` adds the interface methods and stubs to the other backends; use that shape rather than the old `payOfferClient` optional interface if NWC parity is wanted.

### Verdict

The architecture is appropriate, but the current branch is not yet safe to expose as a normal BOLT12 payment path. The node layer is ready; the transaction/event layer needs the hash-persistence and pending-payment corrections above. The upstream BOLT12 branch is the right starting point, but its offer-string fallback and unconditional failure path are not sufficient for Greenlight's reconciled payments.

## 6. What to verify before calling it done

- Creating an amountless offer on Greenlight.
- Receiving a payment to that offer; invoice appears in history with a BOLT12 request string and correct preimage.
- Paying amountless and fixed offers from the normal Send path.
- Re-fetching and paying the same offer more than once.
- Wrong-network and expired offers rejected before `fetchinvoice`.
- Issuer unreachable/timeout leaves the payment pending, not failed, and does not double-record.
- App budget/permission enforcement and NWC pay result.
- Restore/restart with a pending BOLT12 payment.
- A known limitation check: offers are onion-message dependent; a self-offer may still fail.

## 7. Recommendation

Start with the interface and the Greenlight `DecodeOffer`/`PayOfferSync` work, then wire the transaction service and the normal Send path. The native node already supports BOLT12; the Hub already has offer creation and most of the receive path. The work is mostly the same integration the upstream BOLT12 branch started, with Greenlight's preimage, timeout, and pending-payment hardening kept intact.
