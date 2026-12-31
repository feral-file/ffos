package control

// The pairing code of owner-initiated registration (docs/ff1-control-v1.md
// §5.6.5): six digits the controller and the owner's app both show, which
// the owner compares before adding. Like the rest of §5.6 the device never
// runs this: it is the reference the shared fixtures are generated from.

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	// PairingNonceType is the owner app's message carrying its nonce.
	PairingNonceType = "ff1_controller_code_nonce"
	// PairingRevealType is the controller's answer carrying its own.
	PairingRevealType = "ff1_controller_code_reveal"
	pairingCodeLabel  = "ff1-controller-code/v1"
	pairingNonceLen   = 16
)

// PairingCommit is the QR's `cc` for the controller nonce nc.
func PairingCommit(nc []byte) []byte {
	h := sha256.Sum256(nc)
	return h[:pairingNonceLen]
}

// PairingCode is the code for the QR q, the owner app's nonce na and the
// controller's nonce nc. It fails when nc is not the one q commits to: the
// app shows no code for a reveal that was chosen after its own nonce.
func PairingCode(q ControllerQR, na, nc []byte) (string, error) {
	if len(na) != pairingNonceLen || len(nc) != pairingNonceLen {
		return "", errors.New("control: pairing nonces must be 16 bytes")
	}
	if subtle.ConstantTimeCompare(PairingCommit(nc), q.Commit) != 1 {
		return "", errors.New("control: pairing nonce does not match the QR")
	}
	h := sha256.Sum256([]byte(pairingCodeLabel + "|" + q.String() + "|" + b64u(na) + "|" + b64u(nc)))
	return fmt.Sprintf("%06d", binary.BigEndian.Uint32(h[:4])%1_000_000), nil
}
