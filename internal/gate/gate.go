// Package gate implements the optional signature gate: before an image is
// copied, it must carry a valid cosign signature from a trusted key or
// keyless identity and, optionally, signed SLSA provenance that records a
// required source.
package gate

import (
	"context"
	"crypto"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/sigstore/cosign/v3/pkg/cosign"
	"github.com/sigstore/cosign/v3/pkg/oci"
	ociremote "github.com/sigstore/cosign/v3/pkg/oci/remote"
	ctypes "github.com/sigstore/cosign/v3/pkg/types"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore/pkg/cryptoutils"
	"github.com/sigstore/sigstore/pkg/signature"

	"github.com/walkerrandolphsmith/acr-promoter/internal/config"
)

// Verdict is the gate's answer for one image.
type Verdict struct {
	Allowed bool
	// Reason explains a rejection.
	Reason string
}

// Verifier checks one image, addressed by digest, in the source registry.
// A returned error means the check could not be carried out (for example the
// registry was unreachable), which is distinct from a rejection.
type Verifier interface {
	Verify(ctx context.Context, image name.Digest, opts []remote.Option) (Verdict, error)
}

// Cosign verifies cosign signatures and attestations. It reads both the
// classic format (sha256-<digest>.sig and .att tags) and the Sigstore bundle
// format that cosign v3 stores as OCI referrers.
type Cosign struct {
	base       cosign.CheckOpts
	provenance *Requirement
}

// TrustedRootLoader returns the Sigstore trusted root. It is a variable so
// that tests can avoid the network.
var TrustedRootLoader = func(path string) (root.TrustedMaterial, error) {
	if path != "" {
		return root.NewTrustedRootFromPath(path)
	}
	return cosign.TrustedRoot()
}

// NewCosign builds a verifier from the gate configuration.
func NewCosign(g config.Gate) (*Cosign, error) {
	co := cosign.CheckOpts{}
	if g.Key != "" {
		pemBytes, err := os.ReadFile(g.Key)
		if err != nil {
			return nil, fmt.Errorf("gate: reading public key: %w", err)
		}
		pub, err := cryptoutils.UnmarshalPEMToPublicKey(pemBytes)
		if err != nil {
			return nil, fmt.Errorf("gate: parsing public key %s: %w", g.Key, err)
		}
		v, err := signature.LoadVerifier(pub, crypto.SHA256)
		if err != nil {
			return nil, fmt.Errorf("gate: loading public key: %w", err)
		}
		co.SigVerifier = v
		co.IgnoreSCT = true
		co.IgnoreTlog = g.IgnoreTlog
	} else {
		co.Identities = []cosign.Identity{{
			Issuer:        g.Issuer,
			IssuerRegExp:  g.IssuerRegexp,
			Subject:       g.Identity,
			SubjectRegExp: g.IdentityRegexp,
		}}
	}
	// The trusted root carries the transparency log keys and, for keyless
	// verification, the Fulcio certificate authority. A key-based gate that
	// ignores the transparency log needs neither.
	if g.Key == "" || !g.IgnoreTlog {
		tm, err := TrustedRootLoader(g.TrustedRoot)
		if err != nil {
			return nil, fmt.Errorf("gate: loading Sigstore trusted root: %w", err)
		}
		co.TrustedMaterial = tm
	}

	c := &Cosign{base: co}
	if g.Provenance.Required {
		c.provenance = &Requirement{SourceRef: g.Provenance.SourceRef, SourceRepository: g.Provenance.SourceRepository}
	}
	return c, nil
}

// evidence is what verification found for one image.
type evidence struct {
	signed     bool
	statements []Statement
}

// Verify implements Verifier.
func (c *Cosign) Verify(ctx context.Context, image name.Digest, opts []remote.Option) (Verdict, error) {
	regOpts := []ociremote.Option{ociremote.WithRemoteOptions(append(opts, remote.WithContext(ctx))...)}
	var ev evidence
	var problems []error

	// Sigstore bundles attached as OCI referrers (cosign v3 default).
	bundles, _, err := cosign.GetBundles(ctx, image, regOpts)
	if err != nil && isInfrastructure(err) {
		return Verdict{}, fmt.Errorf("listing signature bundles: %w", err)
	}
	if len(bundles) > 0 {
		co := c.base
		co.RegistryClientOpts = regOpts
		co.NewBundleFormat = true
		co.ClaimVerifier = cosign.IntotoSubjectClaimVerifier
		verified, _, err := cosign.VerifyImageAttestations(ctx, image, &co)
		if err != nil {
			if isInfrastructure(err) {
				return Verdict{}, err
			}
			problems = append(problems, err)
		}
		for _, st := range statements(verified) {
			if st.PredicateType == ctypes.CosignSignPredicateType {
				ev.signed = true
			}
			ev.statements = append(ev.statements, st)
		}
	}

	// Classic signatures in the sha256-<digest>.sig tag.
	if !ev.signed {
		co := c.base
		co.RegistryClientOpts = regOpts
		co.ClaimVerifier = cosign.SimpleClaimVerifier
		if _, _, err := cosign.VerifyImageSignatures(ctx, image, &co); err != nil {
			if isInfrastructure(err) {
				return Verdict{}, err
			}
			problems = append(problems, err)
		} else {
			ev.signed = true
		}
	}
	if !ev.signed {
		return Verdict{Reason: "no valid signature: " + summarize(problems)}, nil
	}

	if c.provenance == nil {
		return Verdict{Allowed: true}, nil
	}
	// Classic attestations in the sha256-<digest>.att tag.
	if !c.provenance.anySatisfied(ev.statements) {
		co := c.base
		co.RegistryClientOpts = regOpts
		co.ClaimVerifier = cosign.IntotoSubjectClaimVerifier
		verified, _, err := cosign.VerifyImageAttestations(ctx, image, &co)
		if err != nil && isInfrastructure(err) {
			return Verdict{}, err
		}
		ev.statements = append(ev.statements, statements(verified)...)
	}
	if !c.provenance.anySatisfied(ev.statements) {
		found := 0
		for _, st := range ev.statements {
			if st.IsProvenance() {
				found++
			}
		}
		if found == 0 {
			return Verdict{Reason: "no signed SLSA provenance attestation"}, nil
		}
		return Verdict{Reason: fmt.Sprintf("signed provenance does not record %s", c.provenance)}, nil
	}
	return Verdict{Allowed: true}, nil
}

func (r *Requirement) anySatisfied(sts []Statement) bool {
	for _, st := range sts {
		if r.Satisfied(st) {
			return true
		}
	}
	return false
}

// statements decodes the in-toto statements of verified attestations.
// Entries that do not decode are ignored: they cannot satisfy a requirement.
func statements(sigs []oci.Signature) []Statement {
	var out []Statement
	for _, s := range sigs {
		if s == nil {
			continue
		}
		payload, err := s.Payload()
		if err != nil {
			continue
		}
		if st, err := ParseEnvelope(payload); err == nil {
			out = append(out, st)
		}
	}
	return out
}

// isInfrastructure reports whether err means verification could not be
// attempted, as opposed to a signature that is missing or invalid.
func isInfrastructure(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var terr *transport.Error
	if errors.As(err, &terr) {
		return terr.StatusCode == http.StatusTooManyRequests || terr.StatusCode >= 500 ||
			terr.StatusCode == http.StatusUnauthorized || terr.StatusCode == http.StatusForbidden
	}
	var nerr net.Error
	return errors.As(err, &nerr)
}

func summarize(errs []error) string {
	if len(errs) == 0 {
		return "none found"
	}
	seen := map[string]bool{}
	var parts []string
	for _, e := range errs {
		msg := e.Error()
		if !seen[msg] {
			seen[msg] = true
			parts = append(parts, msg)
		}
	}
	s := strings.Join(parts, "; ")
	if len(s) > 400 {
		s = s[:400] + "..."
	}
	return s
}
