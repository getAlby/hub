package greenlight

import (
	"crypto/sha256"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/ecdsa"
	"github.com/btcsuite/btcd/chaincfg"
	"github.com/lightningnetwork/lnd/lnwire"
	"github.com/lightningnetwork/lnd/zpay32"
)

// realInvoices makes the mock node issue real BOLT 11 strings signed by a
// node key, shaped like lightningd v26.06gl1 on mainnet: its own single-hop
// route hints (alias scids) and min_final_cltv = cltv_final (144).
type realInvoices struct {
	key    *btcec.PrivateKey
	cltv   uint64
	routes [][]zpay32.HopHint
	params *chaincfg.Params
	// mutate, when set, alters an invoice before signinvoice/createinvoice
	// re-signs it (a misbehaving node)
	mutate func(*zpay32.Invoice)
}

func newRealInvoices(routes [][]zpay32.HopHint) *realInvoices {
	k, err := btcec.NewPrivateKey()
	if err != nil {
		panic(err)
	}
	return &realInvoices{key: k, cltv: 144, routes: routes, params: &chaincfg.TestNet3Params}
}

func (r *realInvoices) signer() zpay32.MessageSigner {
	return zpay32.MessageSigner{SignCompact: func(msg []byte) ([]byte, error) {
		h := sha256.Sum256(msg)
		return ecdsa.SignCompact(r.key, h[:], true), nil
	}}
}

func (r *realInvoices) invoice(desc string, deschashonly bool, hash, secret [32]byte, amountMsat, expiry uint64, ts time.Time) string {
	descOpt := zpay32.Description(desc)
	if deschashonly {
		descOpt = zpay32.DescriptionHash(sha256.Sum256([]byte(desc)))
	}
	fv := lnwire.NewRawFeatureVector(lnwire.TLVOnionPayloadRequired, lnwire.PaymentAddrRequired, lnwire.MPPOptional)
	opts := []func(*zpay32.Invoice){
		descOpt,
		zpay32.PaymentAddr(secret),
		zpay32.Features(lnwire.NewFeatureVector(fv, lnwire.Features)),
		zpay32.Expiry(time.Duration(expiry) * time.Second),
		zpay32.CLTVExpiry(r.cltv),
	}
	if amountMsat > 0 {
		opts = append(opts, zpay32.Amount(lnwire.MilliSatoshi(amountMsat)))
	}
	for _, rt := range r.routes {
		opts = append(opts, zpay32.RouteHint(rt))
	}
	inv, err := zpay32.NewInvoice(r.params, hash, ts, opts...)
	if err != nil {
		panic(err)
	}
	s, err := inv.Encode(r.signer())
	if err != nil {
		panic(err)
	}
	return s
}

// resign is what signinvoice/createinvoice do: sign the given invoice with
// the node key, fields unchanged.
func (r *realInvoices) resign(s string) (string, error) {
	inv, err := zpay32.Decode(s, r.params)
	if err != nil {
		return "", err
	}
	inv.Destination = nil
	if r.mutate != nil {
		r.mutate(inv)
	}
	return inv.Encode(r.signer())
}
