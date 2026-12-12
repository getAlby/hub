package greenlight

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"

	"github.com/getAlby/hub/lnclient"
)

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
	hash, err := hex.DecodeString(tx.PaymentHash)
	if err != nil || len(hash) != sha256.Size {
		return false
	}
	if tx.Preimage == "" {
		return false
	}
	preimage, err := hex.DecodeString(tx.Preimage)
	if err != nil || len(preimage) != sha256.Size {
		return false
	}
	sum := sha256.Sum256(preimage)
	return subtle.ConstantTimeCompare(sum[:], hash) == 1
}
