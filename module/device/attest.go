package device

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	_ "embed"
	"encoding/asn1"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/fxamacker/cbor/v2"
	"google.golang.org/api/playintegrity/v1"
)

// Attester checks a platform's attestation of an install.
type Attester interface {
	Verify(ctx context.Context, in AttestationInput) (AttestationResult, error)
}

// AttestationInput is what an install sent with its enrolment.
type AttestationInput struct {
	Platform Platform
	// Challenge is AttestationChallenge(challenge, public key): what the attestation must be made over.
	Challenge [32]byte
	// KeyID is the App Attest key id (base64 standard, as DCAppAttestService.generateKey returns it); iOS only.
	KeyID string
	// Object is the App Attest attestation object (iOS) or the Play Integrity token's text (Android).
	Object []byte
}

// AttestationResult is what a passed attestation says.
type AttestationResult struct {
	// Format is "apple-appattest" or "play-integrity".
	Format string
	// Detail holds the facts worth keeping (environment, verdicts, key id); never a token.
	Detail map[string]string
}

// AppleAppAttestRootPEM is Apple's App Attestation Root CA, as Apple publishes it at
// https://www.apple.com/certificateauthority/Apple_App_Attestation_Root_CA.pem (fetched 2026-12-03, sha256 of the
// file c778d09ac341f7fd9f8f3b19e2b815af6aed4ad4490e1e92c05cb355212a5013; certificate SHA-256 fingerprint
// 1CB9823BA28BA6AD2D33A006941DE2AE4F513EF1D4E831B9F7E0FA7B6242C932, valid 2020-03-18 to 2045-03-15).
//
//go:embed apple_app_attestation_root_ca.pem
var AppleAppAttestRootPEM []byte

// AppAttest checks an iOS App Attest attestation object, as Apple's "Validating apps that connect to your server"
// lays out: the certificate chain to Apple's root, the nonce over the authenticator data and the challenge, the
// key id, the app id, a counter of zero, the environment and the credential id.
type AppAttest struct {
	// AppID is the team id and the bundle id: "ABCDE12345.com.example.app".
	AppID string
	// AllowDevelopment accepts attestations from the development environment (builds run from Xcode). Off in
	// production.
	AllowDevelopment bool
	// Roots replaces Apple's root, for tests only. Nil: AppleAppAttestRootPEM.
	Roots *x509.CertPool
	// Now replaces the clock for the certificates' validity, for tests only.
	Now func() time.Time
}

var (
	appAttestNonceOID = asn1.ObjectIdentifier{1, 2, 840, 113635, 100, 8, 2}
	aaguidProduction  = append([]byte("appattest"), make([]byte, 7)...)
	aaguidDevelopment = []byte("appattestdevelop")
)

type appAttestObject struct {
	Fmt     string `cbor:"fmt"`
	AttStmt struct {
		X5C     [][]byte `cbor:"x5c"`
		Receipt []byte   `cbor:"receipt"`
	} `cbor:"attStmt"`
	AuthData []byte `cbor:"authData"`
}

// Verify checks the attestation object.
func (a *AppAttest) Verify(_ context.Context, in AttestationInput) (AttestationResult, error) {
	fail := func(format string, args ...interface{}) (AttestationResult, error) {
		return AttestationResult{}, fmt.Errorf("App Attest: "+format, args...)
	}
	if a.AppID == "" {
		return fail("AppAttest.AppID is not set")
	}
	if len(in.Object) == 0 || len(in.Object) > 64<<10 {
		return fail("the attestation object is missing or longer than 64 KiB")
	}
	var obj appAttestObject
	dm, err := cbor.DecOptions{MaxNestedLevels: 8, MaxArrayElements: 16, MaxMapPairs: 16}.DecMode()
	if err != nil {
		return fail("building the CBOR decoder: %v", err)
	}
	if err := dm.Unmarshal(in.Object, &obj); err != nil {
		return fail("the attestation object is not CBOR of the expected shape: %v", err)
	}
	if obj.Fmt != "apple-appattest" {
		return fail("format %q, want apple-appattest", truncate(obj.Fmt, 40))
	}
	if len(obj.AttStmt.X5C) < 2 {
		return fail("the statement holds %d certificates, want the credential certificate and its intermediate", len(obj.AttStmt.X5C))
	}
	leaf, err := x509.ParseCertificate(obj.AttStmt.X5C[0])
	if err != nil {
		return fail("parsing the credential certificate: %v", err)
	}
	inter := x509.NewCertPool()
	for i, der := range obj.AttStmt.X5C[1:] {
		c, err := x509.ParseCertificate(der)
		if err != nil {
			return fail("parsing certificate %d of the chain: %v", i+2, err)
		}
		inter.AddCert(c)
	}
	roots := a.Roots
	if roots == nil {
		if err := checkAppleRoot(); err != nil {
			return fail("%v", err)
		}
		roots = x509.NewCertPool()
		if !roots.AppendCertsFromPEM(AppleAppAttestRootPEM) {
			return fail("the embedded Apple App Attestation root does not parse")
		}
	}
	now := time.Now()
	if a.Now != nil {
		now = a.Now()
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}}); err != nil {
		return fail("the certificate chain does not lead to the App Attestation root: %v", err)
	}
	// The nonce: SHA-256(authenticator data || client data hash), in the credential certificate's extension.
	nonce := sha256.Sum256(append(append([]byte{}, obj.AuthData...), in.Challenge[:]...))
	var got []byte
	for _, ext := range leaf.Extensions {
		if ext.Id.Equal(appAttestNonceOID) {
			var seq struct {
				Nonce []byte `asn1:"tag:1,explicit"`
			}
			if _, err := asn1.Unmarshal(ext.Value, &seq); err != nil {
				return fail("the nonce extension does not parse: %v", err)
			}
			got = seq.Nonce
		}
	}
	if got == nil {
		return fail("the credential certificate has no nonce extension (%s)", appAttestNonceOID)
	}
	if !bytes.Equal(got, nonce[:]) {
		return fail("the nonce does not match the challenge: the attestation was made for another enrolment or key")
	}
	pub, ok := leaf.PublicKey.(*ecdsa.PublicKey)
	if !ok {
		return fail("the credential certificate's key is a %T, not ECDSA", leaf.PublicKey)
	}
	point, err := pub.Bytes()
	if err != nil {
		return fail("encoding the credential key: %v", err)
	}
	kid := sha256.Sum256(point)
	given, err := base64.StdEncoding.DecodeString(in.KeyID)
	if err != nil || !bytes.Equal(given, kid[:]) {
		return fail("the key id does not match the credential certificate's key")
	}
	// The authenticator data: rpIdHash(32) flags(1) counter(4) aaguid(16) credIdLen(2) credId ...
	ad := obj.AuthData
	if len(ad) < 55 {
		return fail("the authenticator data is %d bytes, too short", len(ad))
	}
	appHash := sha256.Sum256([]byte(a.AppID))
	if !bytes.Equal(ad[:32], appHash[:]) {
		return fail("the attestation is for another app than %s", a.AppID)
	}
	if c := binary.BigEndian.Uint32(ad[33:37]); c != 0 {
		return fail("the counter is %d, want 0", c)
	}
	env := ""
	switch aaguid := ad[37:53]; {
	case bytes.Equal(aaguid, aaguidProduction):
		env = "production"
	case bytes.Equal(aaguid, aaguidDevelopment):
		if !a.AllowDevelopment {
			return fail("the attestation comes from the development environment, which AppAttest.AllowDevelopment does not allow")
		}
		env = "development"
	default:
		return fail("unknown environment (aaguid %x)", aaguid)
	}
	n := int(binary.BigEndian.Uint16(ad[53:55]))
	if len(ad) < 55+n || !bytes.Equal(ad[55:55+n], kid[:]) {
		return fail("the credential id does not match the key id")
	}
	return AttestationResult{Format: "apple-appattest", Detail: map[string]string{
		"environment": env, "app_attest_key_id": hex.EncodeToString(kid[:]), "receipt_bytes": strconv.Itoa(len(obj.AttStmt.Receipt)),
	}}, nil
}

// PlayIntegrityVerdict is the decoded payload of a Play Integrity token, the fields this package checks.
type PlayIntegrityVerdict struct {
	RequestPackageName       string
	RequestHash              string
	TimestampMillis          int64
	AppRecognitionVerdict    string
	PackageName              string
	CertificateSHA256        []string
	DeviceRecognitionVerdict []string
	AppLicensingVerdict      string
}

// PlayIntegrityDecoder decodes a Play Integrity token into its verdict. GooglePlayIntegrity asks Google's server;
// a service that decrypts tokens itself (with keys from the Play Console) supplies its own.
type PlayIntegrityDecoder interface {
	Decode(ctx context.Context, packageName, token string) (*PlayIntegrityVerdict, error)
}

// GooglePlayIntegrity decodes tokens through Google's decodeIntegrityToken. Build Service with
// playintegrity.NewService and the service account that the Play Console links to the app.
type GooglePlayIntegrity struct {
	Service *playintegrity.Service
}

// Decode asks Google to decode the token.
func (g *GooglePlayIntegrity) Decode(ctx context.Context, packageName, token string) (*PlayIntegrityVerdict, error) {
	if g.Service == nil {
		return nil, errors.New("GooglePlayIntegrity.Service is not set")
	}
	res, err := g.Service.V1.DecodeIntegrityToken(packageName, &playintegrity.DecodeIntegrityTokenRequest{IntegrityToken: token}).Context(ctx).Do()
	if err != nil {
		return nil, fmt.Errorf("Google's decodeIntegrityToken for %s: %w", packageName, err)
	}
	p := res.TokenPayloadExternal
	if p == nil {
		return nil, fmt.Errorf("Google's decodeIntegrityToken for %s returned no payload", packageName)
	}
	v := &PlayIntegrityVerdict{}
	if r := p.RequestDetails; r != nil {
		v.RequestPackageName, v.RequestHash, v.TimestampMillis = r.RequestPackageName, r.RequestHash, r.TimestampMillis
	}
	if a := p.AppIntegrity; a != nil {
		v.AppRecognitionVerdict, v.PackageName, v.CertificateSHA256 = a.AppRecognitionVerdict, a.PackageName, a.CertificateSha256Digest
	}
	if d := p.DeviceIntegrity; d != nil {
		v.DeviceRecognitionVerdict = d.DeviceRecognitionVerdict
	}
	if a := p.AccountDetails; a != nil {
		v.AppLicensingVerdict = a.AppLicensingVerdict
	}
	return v, nil
}

// PlayIntegrity checks an Android Play Integrity token (a standard request whose requestHash is the lower-case
// hex of AttestationInput.Challenge).
type PlayIntegrity struct {
	// PackageName is the app's package name.
	PackageName string
	// CertificateSHA256 lists the app signing certificates' digests as Play reports them (base64url SHA-256). One
	// must match.
	CertificateSHA256 []string
	Decoder           PlayIntegrityDecoder
	// RequireStrongIntegrity asks for MEETS_STRONG_INTEGRITY; otherwise MEETS_DEVICE_INTEGRITY is enough.
	RequireStrongIntegrity bool
	// RequireLicensed asks for an app licensing verdict of LICENSED.
	RequireLicensed bool
	// MaxAge is how old the token's request may be. Default 5 minutes.
	MaxAge time.Duration
	// Now replaces the clock, for tests only.
	Now func() time.Time
}

// Verify decodes the token and checks its verdicts.
func (p *PlayIntegrity) Verify(ctx context.Context, in AttestationInput) (AttestationResult, error) {
	fail := func(format string, args ...interface{}) (AttestationResult, error) {
		return AttestationResult{}, fmt.Errorf("Play Integrity: "+format, args...)
	}
	if p.PackageName == "" || len(p.CertificateSHA256) == 0 || p.Decoder == nil {
		return fail("PlayIntegrity needs PackageName, CertificateSHA256 and a Decoder")
	}
	if len(in.Object) == 0 || len(in.Object) > 16<<10 {
		return fail("the token is missing or longer than 16 KiB")
	}
	v, err := p.Decoder.Decode(ctx, p.PackageName, string(in.Object))
	if err != nil {
		return fail("decoding the token: %v", err)
	}
	if v.RequestPackageName != p.PackageName || v.PackageName != p.PackageName {
		return fail("the token is for package %q (request %q), want %s", truncate(v.PackageName, 100), truncate(v.RequestPackageName, 100), p.PackageName)
	}
	if v.RequestHash != hex.EncodeToString(in.Challenge[:]) {
		return fail("the request hash does not match the challenge: the token was made for another enrolment or key")
	}
	now := time.Now()
	if p.Now != nil {
		now = p.Now()
	}
	maxAge := p.MaxAge
	if maxAge == 0 {
		maxAge = 5 * time.Minute
	}
	at := time.UnixMilli(v.TimestampMillis)
	if at.Before(now.Add(-maxAge)) || at.After(now.Add(time.Minute)) {
		return fail("the request was made at %s, outside the last %s", at.UTC().Format(time.RFC3339), maxAge)
	}
	if v.AppRecognitionVerdict != "PLAY_RECOGNIZED" {
		return fail("app recognition verdict %q, want PLAY_RECOGNIZED", truncate(v.AppRecognitionVerdict, 40))
	}
	signed := false
	for _, c := range v.CertificateSHA256 {
		if slices.Contains(p.CertificateSHA256, c) {
			signed = true
		}
	}
	if !signed {
		return fail("the app is signed with a certificate not in PlayIntegrity.CertificateSHA256")
	}
	want := "MEETS_DEVICE_INTEGRITY"
	if p.RequireStrongIntegrity {
		want = "MEETS_STRONG_INTEGRITY"
	}
	if !slices.Contains(v.DeviceRecognitionVerdict, want) {
		return fail("device recognition verdict %v lacks %s", v.DeviceRecognitionVerdict, want)
	}
	if p.RequireLicensed && v.AppLicensingVerdict != "LICENSED" {
		return fail("app licensing verdict %q, want LICENSED", truncate(v.AppLicensingVerdict, 40))
	}
	return AttestationResult{Format: "play-integrity", Detail: map[string]string{
		"device_recognition": fmt.Sprint(v.DeviceRecognitionVerdict), "app_licensing": v.AppLicensingVerdict,
	}}, nil
}

// appleRootFingerprint is checked once at start, so a changed embedded file cannot pass unnoticed.
const appleRootFingerprint = "1cb9823ba28ba6ad2d33a006941de2ae4f513ef1d4e831b9f7e0fa7b6242c932"

func checkAppleRoot() error {
	b, _ := pem.Decode(AppleAppAttestRootPEM)
	if b == nil {
		return errors.New("the embedded Apple App Attestation root is not PEM")
	}
	sum := sha256.Sum256(b.Bytes)
	if hex.EncodeToString(sum[:]) != appleRootFingerprint {
		return fmt.Errorf("the embedded Apple App Attestation root has fingerprint %x, want %s", sum, appleRootFingerprint)
	}
	return nil
}
