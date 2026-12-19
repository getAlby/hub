package greenlight

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"

	"github.com/getAlby/hub/lnclient"
)

// validPreimage reports whether preimage is the proof for paymentHash.
// Callers use it to compare the two proofs a hosted node can return: the
// full invoice lookup and the WaitAnyInvoice response.
func validPreimage(paymentHash, preimage string) bool {
	hash, err := hex.DecodeString(paymentHash)
	if err != nil || len(hash) != sha256.Size {
		return false
	}
	if preimage == "" {
		return false
	}
	proof, err := hex.DecodeString(preimage)
	if err != nil || len(proof) != sha256.Size {
		return false
	}
	sum := sha256.Sum256(proof)
	return subtle.ConstantTimeCompare(sum[:], hash) == 1
}

// validIncomingPreimage checks a hosted node's payment event against the
// cryptographic invariant of Lightning: SHA-256(preimage) == payment_hash.
//
// A missing preimage is not valid either: the hub rejects a settled payment
// without one ("no preimage in payment"), so publishing it would lose the
// payment. Callers must retry or look it up instead of publishing.
func validIncomingPreimage(tx *lnclient.Transaction) bool {
	if tx == nil {
		return false
	}
	return validPreimage(tx.PaymentHash, tx.Preimage)
}
