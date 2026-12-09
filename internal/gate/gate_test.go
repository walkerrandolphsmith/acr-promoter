package gate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	ggcrregistry "github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/sigstore/sigstore-go/pkg/root"

	"github.com/walkerrandolphsmith/acr-promoter/internal/config"
	"github.com/walkerrandolphsmith/acr-promoter/internal/testutil"
)

func pushRandom(t *testing.T, host, repo string) name.Digest {
	t.Helper()
	img, err := random.Image(128, 1)
	if err != nil {
		t.Fatal(err)
	}
	ref, _ := name.ParseReference(host+"/"+repo+":1.0", name.Insecure)
	if err := remote.Write(ref, img); err != nil {
		t.Fatal(err)
	}
	d, _ := img.Digest()
	dig, _ := name.NewDigest(host+"/"+repo+"@"+d.String(), name.Insecure)
	return dig
}

func keyFile(t *testing.T, s *testutil.Signer) string {
	t.Helper()
	pemBytes, err := s.PublicKeyPEM()
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "cosign.pub")
	if err := os.WriteFile(p, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCosignKeyBased(t *testing.T) {
	srv := httptest.NewServer(ggcrregistry.New(ggcrregistry.Logger(log.New(io.Discard, "", 0))))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	ctx := context.Background()

	trusted, err := testutil.NewSigner()
	if err != nil {
		t.Fatal(err)
	}
	stranger, _ := testutil.NewSigner()

	unsigned := pushRandom(t, host, "team/unsigned")
	signed := pushRandom(t, host, "team/signed")
	if err := trusted.Sign(signed); err != nil {
		t.Fatal(err)
	}
	wrongKey := pushRandom(t, host, "team/wrong-key")
	if err := stranger.Sign(wrongKey); err != nil {
		t.Fatal(err)
	}
	mainBuild := pushRandom(t, host, "team/main")
	if err := trusted.Sign(mainBuild); err != nil {
		t.Fatal(err)
	}
	if err := trusted.AttestProvenance(mainBuild, "https://github.com/contoso/app", "refs/heads/main"); err != nil {
		t.Fatal(err)
	}
	featureBuild := pushRandom(t, host, "team/feature")
	if err := trusted.Sign(featureBuild); err != nil {
		t.Fatal(err)
	}
	if err := trusted.AttestProvenance(featureBuild, "https://github.com/contoso/app", "refs/heads/feature"); err != nil {
		t.Fatal(err)
	}

	base := config.Gate{Enabled: true, Key: keyFile(t, trusted), IgnoreTlog: true}
	plain, err := NewCosign(base)
	if err != nil {
		t.Fatal(err)
	}
	withProv := base
	withProv.Provenance = config.Provenance{Required: true, SourceRef: "refs/heads/main"}
	prov, err := NewCosign(withProv)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name   string
		v      *Cosign
		image  name.Digest
		allow  bool
		reason string
	}{
		{"unsigned", plain, unsigned, false, "no valid signature"},
		{"signed", plain, signed, true, ""},
		{"signed by another key", plain, wrongKey, false, "no valid signature"},
		{"provenance missing", prov, signed, false, "no signed SLSA provenance"},
		{"provenance wrong ref", prov, featureBuild, false, "does not record ref refs/heads/main"},
		{"provenance ok", prov, mainBuild, true, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v, err := tt.v.Verify(ctx, tt.image, nil)
			if err != nil {
				t.Fatalf("Verify error: %v", err)
			}
			if v.Allowed != tt.allow || !strings.Contains(v.Reason, tt.reason) {
				t.Errorf("Verify = %+v, want allowed=%v reason containing %q", v, tt.allow, tt.reason)
			}
		})
	}
}

func TestVerifyRegistryOutageIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	s, _ := testutil.NewSigner()
	v, err := NewCosign(config.Gate{Enabled: true, Key: keyFile(t, s), IgnoreTlog: true})
	if err != nil {
		t.Fatal(err)
	}
	d, _ := name.NewDigest(host+"/team/app@sha256:"+strings.Repeat("a", 64), name.Insecure)
	opts := []remote.Option{remote.WithRetryBackoff(remote.Backoff{Steps: 1})}
	if _, err := v.Verify(context.Background(), d, opts); err == nil {
		t.Fatal("expected an error when the registry is down, not a rejection")
	}
}

func TestNewCosignLoadsTrustedRoot(t *testing.T) {
	var asked []string
	orig := TrustedRootLoader
	defer func() { TrustedRootLoader = orig }()
	TrustedRootLoader = func(path string) (root.TrustedMaterial, error) {
		asked = append(asked, path)
		return &root.BaseTrustedMaterial{}, nil
	}

	if _, err := NewCosign(config.Gate{Enabled: true, Issuer: "https://token.actions.githubusercontent.com",
		IdentityRegexp: "^https://github.com/contoso/", TrustedRoot: "/etc/sigstore/trusted_root.json"}); err != nil {
		t.Fatal(err)
	}
	s, _ := testutil.NewSigner()
	if _, err := NewCosign(config.Gate{Enabled: true, Key: keyFile(t, s)}); err != nil {
		t.Fatal(err)
	}
	if _, err := NewCosign(config.Gate{Enabled: true, Key: keyFile(t, s), IgnoreTlog: true}); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(asked) != "[/etc/sigstore/trusted_root.json ]" {
		t.Errorf("trusted root requests = %q; keyless and key+tlog need one, key without tlog none", asked)
	}

	TrustedRootLoader = func(string) (root.TrustedMaterial, error) { return nil, errors.New("offline") }
	if _, err := NewCosign(config.Gate{Enabled: true, Issuer: "i", Identity: "s"}); err == nil || !strings.Contains(err.Error(), "trusted root") {
		t.Errorf("err = %v", err)
	}
	if _, err := NewCosign(config.Gate{Enabled: true, Key: "/does/not/exist"}); err == nil {
		t.Error("expected an error for a missing key file")
	}
}

func TestIsInfrastructure(t *testing.T) {
	tests := []struct {
		err  error
		want bool
	}{
		{nil, false},
		{errors.New("no matching signatures"), false},
		{context.DeadlineExceeded, true},
		{&transport.Error{StatusCode: 503}, true},
		{&transport.Error{StatusCode: 429}, true},
		{&transport.Error{StatusCode: 401}, true},
		{&transport.Error{StatusCode: 404}, false},
		{fmt.Errorf("wrapped: %w", &transport.Error{StatusCode: 502}), true},
	}
	for _, tt := range tests {
		if got := isInfrastructure(tt.err); got != tt.want {
			t.Errorf("isInfrastructure(%v) = %v", tt.err, got)
		}
	}
}
