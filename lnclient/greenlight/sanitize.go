package greenlight

import (
	"regexp"
	"strings"
	"sync"

	"github.com/tyler-smith/go-bip39"
)

// any line mentioning a mnemonic/seed phrase/secret is dropped entirely
var reSecretLine = regexp.MustCompile(`(?im)^.*(mnemonic|seed phrase|hsm_secret|\bseed\b|secret key|private key).*$`)

// rePrivateKeyBlock matches a PEM private key block (a device key), up to
// its END line or the end of the text if truncated. The BEGIN/END lines are
// caught by reSecretLine, but the base64 body lines are not.
var rePrivateKeyBlock = regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|\z)`)

var (
	bip39Once sync.Once
	bip39Set  map[string]struct{}
)

func bip39WordSet() map[string]struct{} {
	bip39Once.Do(func() {
		words := bip39.GetWordList()
		bip39Set = make(map[string]struct{}, len(words))
		for _, w := range words {
			bip39Set[w] = struct{}{}
		}
	})
	return bip39Set
}

// sanitizeLogText applies sanitizeGlcliOutput line by line, so long text
// (a signer log tail up to 1 MiB) is redacted in full instead of being cut
// at sanitizeGlcliOutput's 4 KiB input cap. Over-long single lines are still
// capped.
func sanitizeLogText(s string) string {
	s = rePrivateKeyBlock.ReplaceAllString(s, "[redacted]")
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = sanitizeGlcliOutput(l)
	}
	return strings.Join(lines, "\n")
}

// sanitizeGlcliOutput removes secrets from glcli output before it is logged
// or returned in an error: lines mentioning a mnemonic, and any run of 12+
// consecutive BIP39 words anywhere in the text.
func sanitizeGlcliOutput(s string) string {
	// Cap input so pathological fuzz/minimize inputs cannot hang.
	if len(s) > 4096 {
		s = s[:4096]
	}
	s = rePrivateKeyBlock.ReplaceAllString(s, "[redacted]")
	s = reSecretLine.ReplaceAllString(s, "[redacted]")
	lines := strings.Split(s, "\n")
	set := bip39WordSet()
	for i, line := range lines {
		fields := strings.Fields(line)
		run := 0
		for _, f := range fields {
			if _, ok := set[strings.ToLower(strings.Trim(f, ".,:;\"'()[]{}<>"))]; ok {
				run++
				if run >= 12 {
					lines[i] = "[redacted]"
					break
				}
			} else {
				run = 0
			}
		}
	}
	return strings.Join(lines, "\n")
}

// SanitizeOutput is the exported form for the hub's signer supervisor.
func SanitizeOutput(s string) string { return sanitizeGlcliOutput(s) }

// SanitizeLogText redacts multi-line log text in full (no 4 KiB cap).
func SanitizeLogText(s string) string { return sanitizeLogText(s) }

// reLongHex matches hex blobs longer than any id the hub shows (a txid or
// hash is 64 chars). CLN embeds raw signed transactions and PSBTs in some
// errors (live testnet B7: a dust withdraw error carried the full signed
// tx); they leak wallet UTXOs into logs and API responses.
var reLongHex = regexp.MustCompile(`[0-9a-fA-F]{100,}`)

// reLongBase64 matches long base64 blobs (PSBTs: "cHNidP8...").
var reLongBase64 = regexp.MustCompile(`[A-Za-z0-9+/]{160,}={0,2}`)

// sanitizeNodeError rewrites a node error for logs and API responses:
// raw transactions/PSBTs are elided and secrets are removed.
func sanitizeNodeError(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	clean := reLongHex.ReplaceAllString(msg, "[raw tx redacted]")
	clean = reLongBase64.ReplaceAllString(clean, "[raw data redacted]")
	clean = sanitizeGlcliOutput(clean)
	if clean == msg {
		return err
	}
	return &sanitizedError{msg: clean, cause: err}
}

// sanitizedError keeps errors.Is/As working (gRPC status checks) while
// printing only the cleaned message.
type sanitizedError struct {
	msg   string
	cause error
}

func (e *sanitizedError) Error() string { return e.msg }
func (e *sanitizedError) Unwrap() error { return e.cause }
