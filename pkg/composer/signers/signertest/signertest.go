// Package signertest makes image signatures for tests, with a certificate authority and logs that need no network.
package signertest

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/secure-systems-lab/go-securesystemslib/dsse"
	bundlev1 "github.com/sigstore/protobuf-specs/gen/pb-go/bundle/v1"
	commonv1 "github.com/sigstore/protobuf-specs/gen/pb-go/common/v1"
	protodsse "github.com/sigstore/protobuf-specs/gen/pb-go/dsse"
	rekorv1 "github.com/sigstore/protobuf-specs/gen/pb-go/rekor/v1"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/testing/ca"
	"github.com/sigstore/sigstore-go/pkg/tlog"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/windsorcli/cli/pkg/composer/signers"
)

// The Sigstore is a signing service for tests.
// It provides signatures in each format that a publisher uses, and the trusted root that accepts them.

// =============================================================================
// Constants
// =============================================================================

const (
	// SignPredicate is the type of a statement that is an image signature.
	SignPredicate = "https://sigstore.dev/cosign/sign/v1"

	// BundleType is the media type of the Sigstore bundles.
	BundleType = "application/vnd.dev.sigstore.bundle.v0.3+json"

	// payloadType is the media type of the statement in a bundle.
	payloadType = "application/vnd.in-toto+json"
)

// timestampExtension is the certificate extension that holds the timestamps of the certificate log.
var timestampExtension = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 11129, 2, 4, 2}

// issuerExtension is the certificate extension that holds the issuer of the identity.
var issuerExtension = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 57264, 1, 1}

// =============================================================================
// Types
// =============================================================================

// Sigstore signs with short-lived certificates. The transparency log of VirtualSigstore records each signature.
type Sigstore struct {
	*ca.VirtualSigstore
	root   *x509.Certificate
	key    *ecdsa.PrivateKey
	logKey *ecdsa.PrivateKey
}

// =============================================================================
// Constructor
// =============================================================================

// New returns a Sigstore with new keys.
func New(t *testing.T) *Sigstore {
	t.Helper()
	virtual, err := ca.NewVirtualSigstore()
	must(t, err)
	s := &Sigstore{VirtualSigstore: virtual, key: NewKey(t), logKey: NewKey(t)}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test root"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageCertSign, IsCA: true, BasicConstraintsValid: true,
	}
	s.root = s.certificate(t, template, template, s.key.Public())
	return s
}

// =============================================================================
// Public Methods
// =============================================================================

// TrustedRoot returns the trusted root that accepts the signatures of s.
func (s *Sigstore) TrustedRoot(context.Context) (root.TrustedMaterial, error) {
	return s, nil
}

// FulcioCertificateAuthorities returns the certificate authority of s.
func (s *Sigstore) FulcioCertificateAuthorities() []root.CertificateAuthority {
	return []root.CertificateAuthority{&root.FulcioCertificateAuthority{
		Root: s.root, ValidityPeriodStart: s.root.NotBefore, ValidityPeriodEnd: s.root.NotAfter,
	}}
}

// CTLogs returns the certificate log of s.
func (s *Sigstore) CTLogs() map[string]*root.TransparencyLog {
	id := s.certificateLogID()
	return map[string]*root.TransparencyLog{hex.EncodeToString(id[:]): {
		ID: id[:], HashFunc: crypto.SHA256, PublicKey: s.logKey.Public(), SignatureHashFunc: crypto.SHA256,
		ValidityPeriodStart: s.root.NotBefore, ValidityPeriodEnd: s.root.NotAfter,
	}}
}

// Layer returns a signature of digest by identity in the simple signing format.
func (s *Sigstore) Layer(t *testing.T, identity, issuer, digest string) signers.Candidate {
	t.Helper()
	leaf, key := s.leaf(t, identity, issuer)
	signed := payload(digest)
	signature := sign(t, key, crypto.SHA256, signed)
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leaf.Raw})
	return signers.Candidate{Payload: signed, Annotations: map[string]string{
		signers.SignatureAnnotation:       base64.StdEncoding.EncodeToString(signature),
		"dev.sigstore.cosign/certificate": string(certificate),
		"dev.sigstore.cosign/bundle":      s.logAnnotation(t, signed, signature, certificate),
	}}
}

// Bundle returns a Sigstore bundle with a statement of the type predicate about digest by identity.
func (s *Sigstore) Bundle(t *testing.T, identity, issuer, digest, predicate string) signers.Candidate {
	t.Helper()
	leaf, key := s.leaf(t, identity, issuer)
	data := statement(digest, predicate)
	signature := sign(t, key, crypto.SHA256, dsse.PAE(payloadType, data))
	envelope := &dsse.Envelope{
		PayloadType: payloadType, Payload: base64.StdEncoding.EncodeToString(data),
		Signatures: []dsse.Signature{{Sig: base64.StdEncoding.EncodeToString(signature)}},
	}
	generated, err := s.GenerateTlogEntry(leaf, envelope, signature, time.Now().Unix(), true)
	must(t, err)
	entry := generated.TransparencyLogEntry()
	entry.KindVersion = &rekorv1.KindVersion{Kind: "dsse", Version: "0.0.1"}
	promise, err := s.RekorSignPayload(tlog.RekorPayload{
		Body:           base64.StdEncoding.EncodeToString(entry.CanonicalizedBody),
		IntegratedTime: entry.IntegratedTime, LogIndex: entry.LogIndex, LogID: hex.EncodeToString(entry.LogId.KeyId),
	})
	must(t, err)
	entry.InclusionPromise = &rekorv1.InclusionPromise{SignedEntryTimestamp: promise}
	return encodeBundle(t, data, signature, &bundlev1.VerificationMaterial{
		Content: &bundlev1.VerificationMaterial_Certificate{
			Certificate: &commonv1.X509Certificate{RawBytes: leaf.Raw},
		},
		TlogEntries: []*rekorv1.TransparencyLogEntry{entry},
	})
}

// =============================================================================
// Private Methods
// =============================================================================

// leaf returns a certificate for identity with a timestamp of the certificate log, and its key.
func (s *Sigstore) leaf(t *testing.T, identity, issuer string) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key := NewKey(t)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(2), NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Minute),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning},
		ExtraExtensions: []pkix.Extension{{Id: issuerExtension, Value: []byte(issuer)}},
	}
	if strings.Contains(identity, "://") {
		uri, err := url.Parse(identity)
		must(t, err)
		template.URIs = []*url.URL{uri}
	} else {
		template.EmailAddresses = []string{identity}
	}
	draft := s.certificate(t, template, s.root, key.Public())
	template.ExtraExtensions = append(template.ExtraExtensions,
		pkix.Extension{Id: timestampExtension, Value: s.timestamps(t, draft.RawTBSCertificate)})
	return s.certificate(t, template, s.root, key.Public()), key
}

// certificate returns template with public, signed with the key of s.
func (s *Sigstore) certificate(
	t *testing.T, template, parent *x509.Certificate, public crypto.PublicKey,
) *x509.Certificate {
	t.Helper()
	data, err := x509.CreateCertificate(rand.Reader, template, parent, public, s.key)
	must(t, err)
	certificate, err := x509.ParseCertificate(data)
	must(t, err)
	return certificate
}

// timestamps returns the content of the timestamp extension for the certificate content, as RFC 6962 defines it.
func (s *Sigstore) timestamps(t *testing.T, content []byte) []byte {
	t.Helper()
	now := binary.BigEndian.AppendUint64(nil, uint64(time.Now().UnixMilli()))
	issuer := sha256.Sum256(s.root.RawSubjectPublicKeyInfo)
	size := len(content)

	signed := append([]byte{0, 0}, now...)
	signed = append(signed, 0, 1)
	signed = append(signed, issuer[:]...)
	signed = append(signed, byte(size>>16), byte(size>>8), byte(size)) // #nosec G115 - test certificates are small
	signed = append(signed, content...)
	signed = append(signed, 0, 0)
	signature := sign(t, s.logKey, crypto.SHA256, signed)

	id := s.certificateLogID()
	timestamp := append([]byte{0}, id[:]...)
	timestamp = append(timestamp, now...)
	timestamp = append(timestamp, 0, 0, 4, 3)
	timestamp = prefixed(timestamp, signature)
	extension, err := asn1.Marshal(prefixed(nil, prefixed(nil, timestamp)))
	must(t, err)
	return extension
}

// certificateLogID returns the ID of the certificate log, which is the digest of its key.
func (s *Sigstore) certificateLogID() [sha256.Size]byte {
	data, err := x509.MarshalPKIXPublicKey(s.logKey.Public())
	if err != nil {
		panic(err)
	}
	return sha256.Sum256(data)
}

// logAnnotation returns the transparency log entry of signature as a layer annotation has it.
func (s *Sigstore) logAnnotation(t *testing.T, signed, signature, certificate []byte) string {
	t.Helper()
	sum := sha256.Sum256(signed)
	body, err := json.Marshal(map[string]any{
		"apiVersion": "0.0.1", "kind": "hashedrekord", "spec": map[string]any{
			"data":      map[string]any{"hash": map[string]any{"algorithm": "sha256", "value": hex.EncodeToString(sum[:])}},
			"signature": map[string]any{"content": signature, "publicKey": map[string]any{"content": certificate}},
		},
	})
	must(t, err)
	id, err := s.RekorLogID()
	must(t, err)
	entry := tlog.RekorPayload{
		Body: base64.StdEncoding.EncodeToString(body), IntegratedTime: time.Now().Unix(), LogIndex: 7, LogID: id,
	}
	promise, err := s.RekorSignPayload(entry)
	must(t, err)
	annotation, err := json.Marshal(map[string]any{"SignedEntryTimestamp": promise, "Payload": entry})
	must(t, err)
	return string(annotation)
}

// =============================================================================
// Helpers
// =============================================================================

// NewKey returns a new P-256 key.
func NewKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	return key
}

// PublicKey returns the public part of key in PEM format.
func PublicKey(t *testing.T, key *ecdsa.PrivateKey) string {
	t.Helper()
	data, err := x509.MarshalPKIXPublicKey(key.Public())
	must(t, err)
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: data}))
}

// KeyLayer returns a signature of digest with key and hash in the simple signing format.
func KeyLayer(t *testing.T, key *ecdsa.PrivateKey, hash crypto.Hash, digest string) signers.Candidate {
	t.Helper()
	signed := payload(digest)
	return signers.Candidate{Payload: signed, Annotations: map[string]string{
		signers.SignatureAnnotation: base64.StdEncoding.EncodeToString(sign(t, key, hash, signed)),
	}}
}

// KeyBundle returns a Sigstore bundle with an image signature of digest with key.
func KeyBundle(t *testing.T, key *ecdsa.PrivateKey, digest string) signers.Candidate {
	t.Helper()
	data := statement(digest, SignPredicate)
	return encodeBundle(t, data, sign(t, key, crypto.SHA256, dsse.PAE(payloadType, data)),
		&bundlev1.VerificationMaterial{Content: &bundlev1.VerificationMaterial_PublicKey{
			PublicKey: &commonv1.PublicKeyIdentifier{Hint: "test"},
		}})
}

// encodeBundle returns the bundle of a signed statement.
func encodeBundle(
	t *testing.T, data, signature []byte, material *bundlev1.VerificationMaterial,
) signers.Candidate {
	t.Helper()
	encoded, err := protojson.Marshal(&bundlev1.Bundle{
		MediaType: BundleType, VerificationMaterial: material,
		Content: &bundlev1.Bundle_DsseEnvelope{DsseEnvelope: &protodsse.Envelope{
			Payload: data, PayloadType: payloadType, Signatures: []*protodsse.Signature{{Sig: signature}},
		}},
	})
	must(t, err)
	return signers.Candidate{Bundle: encoded}
}

// payload returns the content that a signature of digest in the simple signing format covers.
func payload(digest string) []byte {
	return fmt.Appendf(nil, `{"critical":{"identity":{"docker-reference":""},"image":{"docker-manifest-digest":%q},`+
		`"type":"cosign container image signature"},"optional":null}`, digest)
}

// statement returns a statement of the type predicate about digest.
func statement(digest, predicate string) []byte {
	return fmt.Appendf(nil, `{"_type":"https://in-toto.io/Statement/v1","subject":[{"digest":{"sha256":%q}}],`+
		`"predicateType":%q,"predicate":{}}`, strings.TrimPrefix(digest, "sha256:"), predicate)
}

// sign returns the signature of data with key and hash.
func sign(t *testing.T, key *ecdsa.PrivateKey, hash crypto.Hash, data []byte) []byte {
	t.Helper()
	digest := hash.New()
	_, _ = digest.Write(data)
	signature, err := ecdsa.SignASN1(rand.Reader, key, digest.Sum(nil))
	must(t, err)
	return signature
}

// prefixed appends data to start, after the length of data in two bytes.
func prefixed(start, data []byte) []byte {
	length := uint16(len(data)) // #nosec G115 - test data is smaller than 64 kB
	return append(binary.BigEndian.AppendUint16(start, length), data...)
}

// must stops the test when err is not nil.
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
