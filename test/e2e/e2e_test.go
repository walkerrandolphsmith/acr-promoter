//go:build e2e

// Package e2e runs acr-promoter end to end against two real OCI registries.
// Start them with `docker compose -f test/e2e/compose.yaml up -d` (or run
// `make e2e`), then `go test -tags e2e ./test/e2e/`.
//
// The source registry is anonymous; the destination requires a username and
// password, so the run uses the static-credential mode in place of Azure.
package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/walkerrandolphsmith/acr-promoter/internal/app"
	"github.com/walkerrandolphsmith/acr-promoter/internal/testutil"
)

const (
	destUser     = "promoter"
	destPassword = "promoter-e2e"
)

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

var (
	sourceHost = getenv("E2E_SOURCE", "127.0.0.1:5101")
	destHost   = getenv("E2E_DESTINATION", "127.0.0.1:5102")
	destAuth   = remote.WithAuth(&authn.Basic{Username: destUser, Password: destPassword})
)

func waitFor(t *testing.T, host string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		resp, err := http.Get("http://" + host + "/v2/")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusUnauthorized {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("registry %s is not reachable (start it with make e2e-up): %v", host, err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

type fixture struct {
	t      *testing.T
	prefix string
	signer *testutil.Signer
	keyPEM string
}

func (f *fixture) src(ref string) name.Reference {
	r, err := name.ParseReference(sourceHost+"/"+f.prefix+"/"+ref, name.Insecure)
	if err != nil {
		f.t.Fatal(err)
	}
	return r
}

func (f *fixture) dst(ref string) name.Reference {
	r, err := name.ParseReference(destHost+"/"+ref, name.Insecure)
	if err != nil {
		f.t.Fatal(err)
	}
	return r
}

func (f *fixture) pushImage(ref string) v1.Hash {
	f.t.Helper()
	img := ociImage(f.t, "linux", "amd64")
	if err := remote.Write(f.src(ref), img); err != nil {
		f.t.Fatal(err)
	}
	d, _ := img.Digest()
	return d
}

func (f *fixture) digest(ref name.Reference, opts ...remote.Option) string {
	d, err := remote.Head(ref, opts...)
	if err != nil {
		return ""
	}
	return d.Digest.String()
}

// promote runs acr-promoter in-process with the given extra flags and returns
// its exit code and output. The destination password comes from the
// environment, as it would in a pod.
func (f *fixture) promote(extra ...string) (int, string) {
	f.t.Helper()
	args := append([]string{
		"--source-registry", sourceHost, "--source-auth", "anonymous", "--source-insecure",
		"--destination-registry", destHost, "--destination-auth", "static",
		"--destination-username", destUser, "--destination-insecure",
		"--repositories-include", f.prefix + "/**",
		"--retries", "2",
	}, extra...)
	env := map[string]string{"ACR_PROMOTER_DESTINATION_PASSWORD": destPassword}
	var out bytes.Buffer
	code := app.Run(context.Background(), app.Options{
		Args:   args,
		Getenv: func(k string) string { return env[k] },
		Stdout: &out,
		Stderr: &out,
	})
	f.t.Logf("acr-promoter %s\n%s", strings.Join(extra, " "), out.String())
	return code, out.String()
}

func TestEndToEnd(t *testing.T) {
	waitFor(t, sourceHost)
	waitFor(t, destHost)

	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	signer, err := testutil.NewSigner()
	if err != nil {
		t.Fatal(err)
	}
	pemBytes, _ := signer.PublicKeyPEM()
	keyPath := filepath.Join(t.TempDir(), "cosign.pub")
	if err := os.WriteFile(keyPath, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, prefix: "e2e-" + hex.EncodeToString(suffix), signer: signer, keyPEM: keyPath}

	// Seed the source registry.
	f.pushImage("team/app:1.0")
	f.pushImage("team/app:1.1")
	idx := ociIndex(t)
	if err := remote.WriteIndex(f.src("team/multi:1.0"), idx); err != nil {
		t.Fatal(err)
	}
	dockerImg, err := random.Image(256, 1) // Docker v2 schema 2 media types
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(f.src("team/legacy:1.0"), dockerImg); err != nil {
		t.Fatal(err)
	}
	chart := helmLikeArtifact(t)
	if err := remote.Write(f.src("charts/web:0.1.0"), chart); err != nil {
		t.Fatal(err)
	}
	signed := f.pushImage("secure/api:1.0")
	f.pushImage("secure/api:unsigned")
	signedRef, _ := name.NewDigest(sourceHost+"/"+f.prefix+"/secure/api@"+signed.String(), name.Insecure)
	if err := signer.Sign(signedRef); err != nil {
		t.Fatal(err)
	}
	if err := signer.AttestProvenance(signedRef, "https://github.com/contoso/api", "refs/heads/main"); err != nil {
		t.Fatal(err)
	}

	t.Run("dry run copies nothing", func(t *testing.T) {
		code, out := f.promote("--dry-run", "--repositories-exclude", f.prefix+"/secure/**")
		if code != app.ExitOK {
			t.Fatalf("exit code %d", code)
		}
		if !strings.Contains(out, "would copy image="+f.prefix+"/team/app:1.0") || !strings.Contains(out, "would_copy=5") {
			t.Errorf("unexpected output")
		}
		if f.digest(f.dst(f.prefix+"/team/app:1.0"), destAuth) != "" {
			t.Error("dry run wrote to the destination")
		}
	})

	t.Run("copy", func(t *testing.T) {
		code, out := f.promote("--repositories-exclude", f.prefix+"/secure/**")
		if code != app.ExitOK {
			t.Fatalf("exit code %d", code)
		}
		if !strings.Contains(out, "copied=5") {
			t.Errorf("summary does not report 5 copies")
		}
		for _, ref := range []string{"team/app:1.0", "team/app:1.1", "team/multi:1.0", "team/legacy:1.0", "charts/web:0.1.0"} {
			want := f.digest(f.src(ref))
			if got := f.digest(f.dst(f.prefix+"/"+ref), destAuth); got != want {
				t.Errorf("%s: destination digest %q, want %q", ref, got, want)
			}
		}
		m, _ := idx.IndexManifest()
		for _, child := range m.Manifests {
			if f.digest(f.dst(f.prefix+"/team/multi@"+child.Digest.String()), destAuth) == "" {
				t.Errorf("platform manifest %s missing from destination", child.Digest)
			}
		}
	})

	t.Run("second run skips", func(t *testing.T) {
		code, out := f.promote("--repositories-exclude", f.prefix+"/secure/**", "--compare", "digest")
		if code != app.ExitOK {
			t.Fatalf("exit code %d", code)
		}
		if !strings.Contains(out, "copied=0 skipped=5") || !strings.Contains(out, "reason=up-to-date") {
			t.Errorf("second run should skip everything as up to date")
		}
	})

	t.Run("gate", func(t *testing.T) {
		gateArgs := []string{
			"--repositories-include", f.prefix + "/secure/**",
			"--gate-enabled", "--gate-key", keyPath, "--gate-ignore-tlog",
			"--gate-provenance-required", "--gate-provenance-source-ref", "refs/heads/main",
		}
		code, out := f.promote(append(gateArgs, "--gate-fail-on-reject", "--dry-run")...)
		if code != app.ExitPartial {
			t.Errorf("with failOnReject a rejection should exit %d, got %d", app.ExitPartial, code)
		}
		if !strings.Contains(out, "rejected image="+f.prefix+"/secure/api:unsigned") {
			t.Errorf("unsigned image not rejected")
		}

		code, out = f.promote(gateArgs...)
		if code != app.ExitOK {
			t.Fatalf("exit code %d", code)
		}
		if !strings.Contains(out, "copied=1") || !strings.Contains(out, "rejected=1") {
			t.Errorf("expected one copy and one rejection")
		}
		repo := f.prefix + "/secure/api"
		if f.digest(f.dst(repo+":1.0"), destAuth) != signed.String() {
			t.Error("signed image not copied")
		}
		if f.digest(f.dst(repo+":unsigned"), destAuth) != "" {
			t.Error("unsigned image was copied")
		}
		h := strings.TrimPrefix(signed.String(), "sha256:")
		for _, tag := range []string{"sha256-" + h + ".sig", "sha256-" + h + ".att"} {
			if f.digest(f.dst(repo+":"+tag), destAuth) == "" {
				t.Errorf("%s not copied with the image", tag)
			}
		}
	})
}

// ociImage builds a small, valid OCI image with one random gzip layer.
func ociImage(t *testing.T, os, arch string) v1.Image {
	t.Helper()
	layer, err := random.Layer(512, types.OCILayer)
	if err != nil {
		t.Fatal(err)
	}
	img := mutate.MediaType(empty.Image, types.OCIManifestSchema1)
	img = mutate.ConfigMediaType(img, types.OCIConfigJSON)
	img, err = mutate.Append(img, mutate.Addendum{Layer: layer})
	if err != nil {
		t.Fatal(err)
	}
	cf, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	cf = cf.DeepCopy()
	cf.OS, cf.Architecture = os, arch
	img, err = mutate.ConfigFile(img, cf)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

// ociIndex builds a three-platform OCI image index.
func ociIndex(t *testing.T) v1.ImageIndex {
	t.Helper()
	idx := mutate.IndexMediaType(empty.Index, types.OCIImageIndex)
	for _, arch := range []string{"amd64", "arm64", "s390x"} {
		idx = mutate.AppendManifests(idx, mutate.IndexAddendum{
			Add:        ociImage(t, "linux", arch),
			Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: arch}},
		})
	}
	return idx
}

// helmLikeArtifact builds an OCI artifact shaped like a Helm chart: an OCI
// manifest with a non-image config and a single chart layer.
func helmLikeArtifact(t *testing.T) v1.Image {
	t.Helper()
	layer := static.NewLayer([]byte(fmt.Sprintf("chart-%d", time.Now().UnixNano())), "application/vnd.cncf.helm.chart.content.v1.tar+gzip")
	img := mutate.MediaType(empty.Image, types.OCIManifestSchema1)
	img = mutate.ConfigMediaType(img, "application/vnd.cncf.helm.config.v1+json")
	img, err := mutate.Append(img, mutate.Addendum{Layer: layer})
	if err != nil {
		t.Fatal(err)
	}
	return img
}
