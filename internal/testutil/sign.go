// Package testutil signs and attests images in test registries with a
// throwaway key, in the classic cosign format, without a transparency log.
// It is used by unit and end-to-end tests only.
package testutil

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/sigstore/cosign/v3/pkg/oci/mutate"
	ociremote "github.com/sigstore/cosign/v3/pkg/oci/remote"
	"github.com/sigstore/cosign/v3/pkg/oci/static"
	ctypes "github.com/sigstore/cosign/v3/pkg/types"
	"github.com/sigstore/sigstore/pkg/cryptoutils"
	"github.com/sigstore/sigstore/pkg/signature"
	"github.com/sigstore/sigstore/pkg/signature/dsse"
	"github.com/sigstore/sigstore/pkg/signature/payload"
)

// Signer holds a throwaway ECDSA P-256 key.
type Signer struct {
	sv  signature.SignerVerifier
	pub crypto.PublicKey
}

// NewSigner generates a key.
func NewSigner() (*Signer, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	sv, err := signature.LoadECDSASignerVerifier(priv, crypto.SHA256)
	if err != nil {
		return nil, err
	}
	return &Signer{sv: sv, pub: priv.Public()}, nil
}

// PublicKeyPEM returns the public key in PEM form, as cosign.pub would hold it.
func (s *Signer) PublicKeyPEM() ([]byte, error) {
	return cryptoutils.MarshalPublicKeyToPEM(s.pub)
}

// Sign attaches a classic cosign signature to the image at d.
func (s *Signer) Sign(d name.Digest, opts ...remote.Option) error {
	body, err := payload.Cosign{Image: d}.MarshalJSON()
	if err != nil {
		return err
	}
	sig, err := s.sv.SignMessage(strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	ociSig, err := static.NewSignature(body, base64.StdEncoding.EncodeToString(sig))
	if err != nil {
		return err
	}
	ro := ociremote.WithRemoteOptions(opts...)
	se, err := ociremote.SignedEntity(d, ro)
	if err != nil {
		return err
	}
	se, err = mutate.AttachSignatureToEntity(se, ociSig)
	if err != nil {
		return err
	}
	return ociremote.WriteSignatures(d.Repository, se, ro)
}

// AttestProvenance attaches a signed SLSA v1 provenance attestation that
// records the given GitHub-style source repository and ref.
func (s *Signer) AttestProvenance(d name.Digest, repository, ref string, opts ...remote.Option) error {
	statement := map[string]any{
		"_type":         "https://in-toto.io/Statement/v1",
		"predicateType": "https://slsa.dev/provenance/v1",
		"subject": []map[string]any{{
			"name":   d.Repository.Name(),
			"digest": map[string]string{"sha256": strings.TrimPrefix(d.DigestStr(), "sha256:")},
		}},
		"predicate": map[string]any{
			"buildDefinition": map[string]any{
				"buildType": "https://actions.github.io/buildtypes/workflow/v1",
				"externalParameters": map[string]any{
					"workflow": map[string]any{"ref": ref, "repository": repository, "path": ".github/workflows/release.yml"},
				},
			},
			"runDetails": map[string]any{"builder": map[string]any{"id": "https://github.com/actions/runner"}},
		},
	}
	body, err := json.Marshal(statement)
	if err != nil {
		return err
	}
	wrapped := dsse.WrapSigner(s.sv, ctypes.IntotoPayloadType)
	envelope, err := wrapped.SignMessage(strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	att, err := static.NewAttestation(envelope, static.WithLayerMediaType(types.MediaType(ctypes.DssePayloadType)))
	if err != nil {
		return err
	}
	ro := ociremote.WithRemoteOptions(opts...)
	se, err := ociremote.SignedEntity(d, ro)
	if err != nil {
		return err
	}
	se, err = mutate.AttachAttestationToEntity(se, att)
	if err != nil {
		return err
	}
	return ociremote.WriteAttestations(d.Repository, se, ro)
}
