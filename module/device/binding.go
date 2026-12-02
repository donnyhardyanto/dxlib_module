package device

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
)

// The messages the device key signs. An app builds the same bytes and signs them with ECDSA P-256 over SHA-256
// (the Secure Enclave's and the Android Keystore's SHA256withECDSA), sending the signature as ASN.1 DER.

// EnrolmentMessage is what the device key signs at enrolment: it binds the key to the server's challenge.
//
//	"dxlib-device-enrol/v1\n" || challenge || SHA-256(public key DER)
func EnrolmentMessage(challenge, publicKey []byte) []byte {
	kh := sha256.Sum256(publicKey)
	m := append([]byte("dxlib-device-enrol/v1\n"), challenge...)
	return append(m, kh[:]...)
}

// AttestationChallenge is what the platform attestation is made over, so it vouches for this key and this
// enrolment: SHA-256(EnrolmentMessage). On iOS pass it as the clientDataHash of
// DCAppAttestService.attestKey; on Android pass its lower-case hex as the requestHash of a standard Play Integrity
// request.
func AttestationChallenge(challenge, publicKey []byte) [32]byte {
	return sha256.Sum256(EnrolmentMessage(challenge, publicKey))
}

// ProofMessage is what the device key signs for every use of a token:
//
//	"dxlib-device-proof/v1\n" || method || "\n" || path || "\n" || unix ms || "\n" || hex SHA-256(token) || "\n" || bodySHA256
//
// method and path are the request's (for Refresh: "REFRESH" and the device id; for Claim: "CLAIM" and the device
// id, with an empty token). bodySHA256 is the lower-case hex SHA-256 of the request body, or "" when the service
// does not bind bodies.
func ProofMessage(method, path string, unixMillis int64, token, bodySHA256 string) []byte {
	th := sha256.Sum256([]byte(token))
	return []byte("dxlib-device-proof/v1\n" + method + "\n" + path + "\n" + strconv.FormatInt(unixMillis, 10) + "\n" +
		hex.EncodeToString(th[:]) + "\n" + bodySHA256)
}

// Proof is a device's signature over a ProofMessage.
type Proof struct {
	// UnixMillis is the time the device signed it.
	UnixMillis int64
	// Signature is the ECDSA signature, ASN.1 DER.
	Signature []byte
}

// parsePublicKey accepts only an uncompressed or compressed P-256 key in DER SubjectPublicKeyInfo, the key the
// Secure Enclave and the Android Keystore make.
func parsePublicKey(der []byte) (*ecdsa.PublicKey, error) {
	if len(der) == 0 || len(der) > 512 {
		return nil, errors.New("the public key is missing or too long")
	}
	k, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil, fmt.Errorf("the public key is not DER SubjectPublicKeyInfo: %w", err)
	}
	ek, ok := k.(*ecdsa.PublicKey)
	if !ok || ek.Curve != elliptic.P256() {
		return nil, fmt.Errorf("the public key is a %T, not an ECDSA P-256 key", k)
	}
	return ek, nil
}

// verifySignature checks an ASN.1 ECDSA signature over SHA-256(msg).
func verifySignature(pub *ecdsa.PublicKey, msg, sig []byte) bool {
	if len(sig) == 0 || len(sig) > 80 {
		return false
	}
	h := sha256.Sum256(msg)
	return ecdsa.VerifyASN1(pub, h[:], sig)
}

func keyID(der []byte) string {
	h := sha256.Sum256(der)
	return hex.EncodeToString(h[:])
}

func hashText(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}
