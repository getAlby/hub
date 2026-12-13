# PR Draft: Greenlight backend — open questions and integration suggestions

**Target repo:** `getAlby/hub` (base `master`)  
**Head:** `welliv:pr/5-open-questions` (branch from `feat/greenlight-backend`)  
**Tags:** @cdecker (Blockstream/Greenlight), @moritz, @rolznz (Alby)

> Note: correct GitHub handle is `@rolznz` (Roland), not `@rolanz`.

---

## Title

`feat(greenlight): mainnet-validated backend — open questions and integration asks for Alby + Blockstream`

---

## Body

### The short version

Alby Hub now has a Greenlight backend that works on mainnet. Blockstream hosts the Lightning node; the VLS signer and keys stay on the user's machine. The backend is code complete, tested, and validated with real funds.

This PR is a **coordination vehicle** for the remaining questions before the four code PRs (backend, setup/recover UI, LSPS2 JIT, authenticated backups) are opened.

---

### What works today

- **JIT channels via LSPS2** — first inbound payment creates a channel automatically (gl-plugin `LspInvoice`).
- **LSPS1 manual channel purchase via Olympus by ZEUS** — paid, channel opened, visible in `/channels`, payments flow. **This proves LSPS1 works end-to-end on Greenlight.**
- **BOLT11 pay/receive, keysend, budgets, isolated apps, withdrawal, backup/restore, channel close** — all exercised on mainnet.
- **Signer lifecycle** — Hub-managed process with 15s health check, SIGTERM→SIGKILL, orphan reaping, atomic pid-file.

36 `LNClient` methods implemented; 32 fully working, 4 stubs (3 hold invoice methods + `sign_message`), 1 no-op (`ResetRouter`). `go test -race ./...` passes; signer lifecycle 10x; regtest matrix; NWC transport suite.

---

### Questions for Alby (@moritz, @rolznz)

1. **Opt-in experimental backend**: Are you open to shipping Greenlight as an opt-in experimental backend? The code is behind `LN_BACKEND_TYPE=GREENLIGHT`.
2. **LSPS1 order tracking**: Can we add order status polling after payment and a clear failure state instead of an infinite "Opening channel" spinner?
3. **Partner license / onboarding**: Can Alby and Blockstream agree a partner license so users don't upload certificates or manage glcli? Two models work:
   - Greenlight-managed cert lifecycle (preferred)
   - Alby-managed cert via CI-injected API key
4. **Review priority**: Can reviewers start with the payment-safety paths (`lnclient/greenlight/payments.go`, `greenlight.go`, `jit*.go`, `service/gl_signer.go`)?
5. **Merge order**: PR 1 first; PR 2 and PR 3 stacked on PR 1; PR 4 independent. Acceptable?

### Questions for Blockstream (@cdecker)

1. **Hold invoices**: Can hosted nodes expose `cln.HtlcAccepted` (hold plugin / `SubscribeHtlcEvents` via cln-grpc or gl-plugin)? This is the main parity gap with LDK/CLN and matters for escrow, swaps, and conditional agent payments.
2. **BOLT12 payment**: cln-grpc has no `PayOffer` RPC. Can Greenlight sponsor adding it so CLN and Greenlight can pay BOLT12 offers (LDK already can)?
3. **Signer/message signing**: `sign_message` is intentionally blocked (GL#739). Is there a safe path (domain separation, nonce/expiry, non-blocking rejection)?
4. **Signer lifecycle**: We supervise `glcli signer run` as a Hub-managed process (15s health check, SIGTERM→SIGKILL, orphan reaping, atomic pid-file). Is that the expected integration model?
5. **glcli distribution**: Can we get an official binary distribution channel with reproducible SHA-256 per release? The Hub pins the hash.
6. **Node domain suffix**: Code and docs conflict (`gl1<id>.nodes.gl.blckstrm.com` vs `gl1<id>.gl.blckstrm.com`). Which is correct?
7. **`scheduler export`**: Is it safe to test/document as an exit path with channels open?
8. **Maintenance/SLA**: Who maintains the backend long-term? What support SLA applies to hosted nodes (frozen node response, cert rotation)?

### Joint suggestions

- **Greenlight**: hosted nodes + fixes for #750/#751/#752 + hold/PayOffer support + long-term maintenance.
- **Alby**: opt-in experimental backend, setup/recover UI, LSPS1 order tracking, review and ship.
- **welliv (bridge)**: prove the use case end-to-end, connect both teams, hand over maintenance. Not the long-term maintainer.

### Evidence

- Mainnet build: `v1.24.8+gl-ef7cd8f2`, commit `ef7cd8f2bfa20ab6c50f3313f5afe1b328cc51c6`
- Mainnet exercised: registration, JIT inbound (LSPS2), LSPS1 Olympus (success), BOLT11 pay/receive, keysend, budgets, isolated apps, withdrawal, stop/start seed cycle, signer kill, orphan reaping, backup/restore, channel close

---

## Opening the PR (commands, not executed)

```bash
# 1. Branch from feat/greenlight-backend
git checkout feat/greenlight-backend
git pull origin feat/greenlight-backend
git checkout -b pr/5-open-questions

# 2. Add the open-questions doc
cp /root/PR_OPEN_QUESTIONS.md docs/greenlight/OPEN-QUESTIONS.md
git add docs/greenlight/OPEN-QUESTIONS.md
git commit -m "docs(greenlight): open questions for Alby + Blockstream integration"

# 3. Push to fork
git push -u origin pr/5-open-questions

# 4. Open PR
gh pr create \
  --repo getAlby/hub \
  --base master \
  --head welliv:pr/5-open-questions \
  --title "feat(greenlight): mainnet-validated backend — open questions and integration asks for Alby + Blockstream" \
  --body-file /root/PR_OPEN_QUESTIONS.md
```

---

## Before opening

- [ ] Confirm `git remote -v` points to `welliv/hub` (fork), not upstream
- [ ] Decide whether this is a PR or a GitHub Discussion (Alby discussion per HANDOFF.md)
- [ ] Confirm tags: `@cdecker`, `@moritz`, `@rolznz` (not `@rolanz`)
- [ ] Attach mainnet evidence (redacted) if available
- [ ] Ensure no secrets/IPs/paths in the PR body (per AGENTS.md)