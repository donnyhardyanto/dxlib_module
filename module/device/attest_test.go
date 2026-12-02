package device

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/fxamacker/cbor/v2"
)

const testAppID = "ABCDE12345.com.example.app"

// testCA is a certificate authority made for one test, standing in for Apple's.
type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newCert(t *testing.T, tmpl *x509.Certificate, parent *testCA, pub, signer interface{}) *x509.Certificate {
	t.Helper()
	p := tmpl
	if parent != nil {
		p = parent.cert
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, p, pub, signer)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func newCA(t *testing.T, name string, parent *testCA) *testCA {
	t.Helper()
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign}
	signer := k
	if parent != nil {
		signer = parent.key
	}
	return &testCA{cert: newCert(t, tmpl, parent, &k.PublicKey, signer), key: k}
}

// appAttestFixture builds an attestation object as an iPhone would, over challenge, for appID and an aaguid.
type appAttestFixture struct {
	object []byte
	keyID  string
	roots  *x509.CertPool
}

type fixtureOptions struct {
	appID   string
	aaguid  []byte
	counter uint32
	// nonceOver replaces the challenge the nonce is computed over.
	nonceOver *[32]byte
	noNonce   bool
	credID    []byte
}

func buildAppAttest(t *testing.T, challenge [32]byte, o fixtureOptions) appAttestFixture {
	t.Helper()
	if o.appID == "" {
		o.appID = testAppID
	}
	if o.aaguid == nil {
		o.aaguid = aaguidProduction
	}
	root := newCA(t, "test App Attestation Root", nil)
	inter := newCA(t, "test App Attestation CA 1", root)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	point, _ := key.PublicKey.Bytes()
	kid := sha256.Sum256(point)
	cred := o.credID
	if cred == nil {
		cred = kid[:]
	}
	appHash := sha256.Sum256([]byte(o.appID))
	ad := append([]byte{}, appHash[:]...)
	ad = append(ad, 0x40)
	ad = binary.BigEndian.AppendUint32(ad, o.counter)
	ad = append(ad, o.aaguid...)
	ad = binary.BigEndian.AppendUint16(ad, uint16(len(cred)))
	ad = append(ad, cred...)
	ad = append(ad, 0xa5, 0x01, 0x02) // the start of a COSE key; not read
	over := challenge
	if o.nonceOver != nil {
		over = *o.nonceOver
	}
	nonce := sha256.Sum256(append(append([]byte{}, ad...), over[:]...))
	ext, _ := asn1.Marshal(struct {
		Nonce []byte `asn1:"tag:1,explicit"`
	}{nonce[:]})
	leafT := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: hex.EncodeToString(kid[:])},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(72 * time.Hour)}
	if !o.noNonce {
		leafT.ExtraExtensions = []pkix.Extension{{Id: appAttestNonceOID, Value: ext}}
	}
	leaf := newCert(t, leafT, inter, &key.PublicKey, inter.key)
	obj := map[string]interface{}{"fmt": "apple-appattest", "authData": ad,
		"attStmt": map[string]interface{}{"x5c": [][]byte{leaf.Raw, inter.cert.Raw}, "receipt": []byte("receipt")}}
	raw, err := cbor.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(root.cert)
	return appAttestFixture{object: raw, keyID: base64.StdEncoding.EncodeToString(kid[:]), roots: roots}
}

func TestAppAttestAcceptsAGenuineAttestation(t *testing.T) {
	ch := sha256.Sum256([]byte("challenge"))
	f := buildAppAttest(t, ch, fixtureOptions{})
	a := &AppAttest{AppID: testAppID, Roots: f.roots}
	res, err := a.Verify(context.Background(), AttestationInput{Platform: IOS, Challenge: ch, KeyID: f.keyID, Object: f.object})
	if err != nil {
		t.Fatal(err)
	}
	if res.Format != "apple-appattest" || res.Detail["environment"] != "production" {
		t.Fatalf("result %+v", res)
	}
	dev := buildAppAttest(t, ch, fixtureOptions{aaguid: aaguidDevelopment})
	a = &AppAttest{AppID: testAppID, Roots: dev.roots}
	if _, err := a.Verify(context.Background(), AttestationInput{Challenge: ch, KeyID: dev.keyID, Object: dev.object}); err == nil ||
		!strings.Contains(err.Error(), "development") {
		t.Fatalf("development attestation without AllowDevelopment: %v", err)
	}
	a.AllowDevelopment = true
	if res, err := a.Verify(context.Background(), AttestationInput{Challenge: ch, KeyID: dev.keyID, Object: dev.object}); err != nil || res.Detail["environment"] != "development" {
		t.Fatalf("development attestation allowed: %+v, %v", res, err)
	}
}

func TestAppAttestRefusesWhatDoesNotMatch(t *testing.T) {
	ch := sha256.Sum256([]byte("challenge"))
	other := sha256.Sum256([]byte("another enrolment"))
	good := buildAppAttest(t, ch, fixtureOptions{})
	cases := []struct {
		name string
		f    appAttestFixture
		in   func(f appAttestFixture) AttestationInput
		app  string
		want string
	}{
		{"another challenge", good, func(f appAttestFixture) AttestationInput {
			return AttestationInput{Challenge: other, KeyID: f.keyID, Object: f.object}
		}, "", "nonce does not match"},
		{"nonce over another challenge", buildAppAttest(t, ch, fixtureOptions{nonceOver: &other}), nil, "", "nonce does not match"},
		{"no nonce extension", buildAppAttest(t, ch, fixtureOptions{noNonce: true}), nil, "", "no nonce extension"},
		{"another app", good, nil, "ZZZZZ99999.com.example.other", "another app"},
		{"counter not zero", buildAppAttest(t, ch, fixtureOptions{counter: 1}), nil, "", "counter"},
		{"unknown environment", buildAppAttest(t, ch, fixtureOptions{aaguid: []byte("0123456789abcdef")}), nil, "", "unknown environment"},
		{"credential id", buildAppAttest(t, ch, fixtureOptions{credID: make([]byte, 32)}), nil, "", "credential id"},
		{"key id", good, func(f appAttestFixture) AttestationInput {
			return AttestationInput{Challenge: ch, KeyID: base64.StdEncoding.EncodeToString(make([]byte, 32)), Object: f.object}
		}, "", "key id"},
		{"not CBOR", good, func(f appAttestFixture) AttestationInput {
			return AttestationInput{Challenge: ch, KeyID: f.keyID, Object: []byte("{json}")}
		}, "", "CBOR"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := AttestationInput{Challenge: ch, KeyID: c.f.keyID, Object: c.f.object}
			if c.in != nil {
				in = c.in(c.f)
			}
			app := testAppID
			if c.app != "" {
				app = c.app
			}
			_, err := (&AppAttest{AppID: app, Roots: c.f.roots}).Verify(context.Background(), in)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want an error with %q", err, c.want)
			}
		})
	}
	// A chain that does not lead to the configured root (here: Apple's real one).
	if _, err := (&AppAttest{AppID: testAppID}).Verify(context.Background(), AttestationInput{Challenge: ch, KeyID: good.keyID, Object: good.object}); err == nil ||
		!strings.Contains(err.Error(), "App Attestation root") {
		t.Fatalf("self-made chain against Apple's root: %v", err)
	}
}

func TestEmbeddedAppleRootIsApples(t *testing.T) {
	if err := checkAppleRoot(); err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(AppleAppAttestRootPEM) {
		t.Fatal("the embedded root does not parse")
	}
}

type fakeDecoder struct {
	v   *PlayIntegrityVerdict
	err error
}

func (f fakeDecoder) Decode(context.Context, string, string) (*PlayIntegrityVerdict, error) {
	if f.err != nil {
		return nil, f.err
	}
	c := *f.v
	return &c, nil
}

func TestPlayIntegrityChecksEveryVerdict(t *testing.T) {
	ch := sha256.Sum256([]byte("challenge"))
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	good := PlayIntegrityVerdict{RequestPackageName: "com.example.app", RequestHash: hex.EncodeToString(ch[:]), TimestampMillis: now.Add(-time.Minute).UnixMilli(),
		AppRecognitionVerdict: "PLAY_RECOGNIZED", PackageName: "com.example.app", CertificateSHA256: []string{"cert-digest"},
		DeviceRecognitionVerdict: []string{"MEETS_DEVICE_INTEGRITY"}, AppLicensingVerdict: "LICENSED"}
	check := func(v PlayIntegrityVerdict, strong bool, decErr error) error {
		p := &PlayIntegrity{PackageName: "com.example.app", CertificateSHA256: []string{"cert-digest"}, Decoder: fakeDecoder{v: &v, err: decErr},
			RequireStrongIntegrity: strong, RequireLicensed: true, Now: func() time.Time { return now }}
		_, err := p.Verify(context.Background(), AttestationInput{Platform: Android, Challenge: ch, Object: []byte("token")})
		return err
	}
	if err := check(good, false, nil); err != nil {
		t.Fatalf("genuine verdict: %v", err)
	}
	for name, c := range map[string]struct {
		mod    func(v *PlayIntegrityVerdict)
		strong bool
		decErr error
		want   string
	}{
		"another challenge": {func(v *PlayIntegrityVerdict) { v.RequestHash = strings.Repeat("0", 64) }, false, nil, "request hash"},
		"another package":   {func(v *PlayIntegrityVerdict) { v.PackageName = "com.evil" }, false, nil, "package"},
		"unrecognised app":  {func(v *PlayIntegrityVerdict) { v.AppRecognitionVerdict = "UNRECOGNIZED_VERSION" }, false, nil, "PLAY_RECOGNIZED"},
		"another signer":    {func(v *PlayIntegrityVerdict) { v.CertificateSHA256 = []string{"other"} }, false, nil, "certificate"},
		"basic integrity":   {func(v *PlayIntegrityVerdict) { v.DeviceRecognitionVerdict = []string{"MEETS_BASIC_INTEGRITY"} }, false, nil, "MEETS_DEVICE_INTEGRITY"},
		"strong required":   {func(v *PlayIntegrityVerdict) {}, true, nil, "MEETS_STRONG_INTEGRITY"},
		"old request":       {func(v *PlayIntegrityVerdict) { v.TimestampMillis = now.Add(-time.Hour).UnixMilli() }, false, nil, "outside"},
		"unlicensed":        {func(v *PlayIntegrityVerdict) { v.AppLicensingVerdict = "UNLICENSED" }, false, nil, "LICENSED"},
		"decoder fails":     {func(v *PlayIntegrityVerdict) {}, false, errors.New("HTTP 403 from Google"), "HTTP 403"},
	} {
		v := good
		v.CertificateSHA256 = append([]string(nil), good.CertificateSHA256...)
		v.DeviceRecognitionVerdict = append([]string(nil), good.DeviceRecognitionVerdict...)
		c.mod(&v)
		if err := check(v, c.strong, c.decErr); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error with %q", name, err, c.want)
		}
	}
}

func TestOnlyP256KeysAreAccepted(t *testing.T) {
	p256, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKIXPublicKey(&p256.PublicKey)
	if _, err := parsePublicKey(der); err != nil {
		t.Fatalf("P-256: %v", err)
	}
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	der384, _ := x509.MarshalPKIXPublicKey(&p384.PublicKey)
	rk, _ := rsa.GenerateKey(rand.Reader, 2048)
	derRSA, _ := x509.MarshalPKIXPublicKey(&rk.PublicKey)
	for name, d := range map[string][]byte{"P-384": der384, "RSA": derRSA, "empty": nil, "garbage": []byte("not a key")} {
		if _, err := parsePublicKey(d); err == nil {
			t.Errorf("%s key accepted", name)
		}
	}
}

func TestMessagesAreFixed(t *testing.T) {
	// The app builds the same bytes; a change here breaks every app, so the layout is pinned.
	ch := []byte{1, 2, 3}
	pk := []byte("public key")
	kh := sha256.Sum256(pk)
	if got, want := string(EnrolmentMessage(ch, pk)), "dxlib-device-enrol/v1\n\x01\x02\x03"+string(kh[:]); got != want {
		t.Fatalf("EnrolmentMessage %q", got)
	}
	th := sha256.Sum256([]byte("tok"))
	want := "dxlib-device-proof/v1\nGET\n/api/x\n1700000000000\n" + hex.EncodeToString(th[:]) + "\nbody"
	if got := string(ProofMessage("GET", "/api/x", 1700000000000, "tok", "body")); got != want {
		t.Fatalf("ProofMessage %q", got)
	}
}
