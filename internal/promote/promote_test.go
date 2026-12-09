package promote

import (
	"bytes"
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	ggcrregistry "github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/walkerrandolphsmith/acr-promoter/internal/config"
	"github.com/walkerrandolphsmith/acr-promoter/internal/filter"
	"github.com/walkerrandolphsmith/acr-promoter/internal/gate"
	"github.com/walkerrandolphsmith/acr-promoter/internal/logging"
	"github.com/walkerrandolphsmith/acr-promoter/internal/plan"
	"github.com/walkerrandolphsmith/acr-promoter/internal/registry"
	"github.com/walkerrandolphsmith/acr-promoter/internal/testutil"
)

type env struct {
	t        *testing.T
	src, dst string
	logs     *syncBuffer
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func newRegistry(t *testing.T, wrap func(http.Handler) http.Handler) string {
	t.Helper()
	h := ggcrregistry.New(ggcrregistry.Logger(log.New(io.Discard, "", 0)), ggcrregistry.WithReferrersSupport(true))
	if wrap != nil {
		h = wrap(h)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

func newEnv(t *testing.T) *env {
	return &env{t: t, src: newRegistry(t, nil), dst: newRegistry(t, nil), logs: &syncBuffer{}}
}

func (e *env) ref(host, s string) name.Reference {
	r, err := name.ParseReference(host+"/"+s, name.Insecure)
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

func (e *env) pushImage(host, ref string) v1.Hash {
	e.t.Helper()
	img, err := random.Image(256, 1)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := remote.Write(e.ref(host, ref), img); err != nil {
		e.t.Fatal(err)
	}
	d, _ := img.Digest()
	return d
}

func (e *env) digest(host, ref string) string {
	e.t.Helper()
	d, err := remote.Head(e.ref(host, ref))
	if err != nil {
		return ""
	}
	return d.Digest.String()
}

func (e *env) engine(mutate func(*Engine)) *Engine {
	e.t.Helper()
	src, err := registry.New(registry.Options{Host: e.src, Insecure: true, Retries: 1})
	if err != nil {
		e.t.Fatal(err)
	}
	dst, err := registry.New(registry.Options{Host: e.dst, Insecure: true, Retries: 1})
	if err != nil {
		e.t.Fatal(err)
	}
	eng := &Engine{
		Source: src, Destination: dst,
		Concurrency: 4,
		Log:         logging.New(e.logs, "text", "debug"),
		LogSkipped:  true,
	}
	if mutate != nil {
		mutate(eng)
	}
	return eng
}

func (e *env) run(mutate func(*Engine)) Summary {
	e.t.Helper()
	sum, err := e.engine(mutate).Run(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return sum
}

func TestCopyAndSkip(t *testing.T) {
	e := newEnv(t)
	d1 := e.pushImage(e.src, "team/app:1.0")
	e.pushImage(e.src, "team/app:1.1")
	e.pushImage(e.src, "team/api:2.0")
	e.pushImage(e.dst, "team/app:1.0") // already promoted (different content, same tag)

	sum := e.run(nil)
	want := Counts{Total: 3, Copied: 2, Skipped: 1}
	if sum.Counts != want {
		t.Fatalf("counts = %+v, want %+v\n%s", sum.Counts, want, e.logs)
	}
	if e.digest(e.dst, "team/app:1.1") != e.digest(e.src, "team/app:1.1") {
		t.Error("team/app:1.1 not copied by digest")
	}
	if e.digest(e.dst, "team/app:1.0") == d1.String() {
		t.Error("an existing tag must not be overwritten without force")
	}
	logs := e.logs.String()
	for _, w := range []string{"copied image=team/api:2.0", "skipped image=team/app:1.0 reason=exists", "repository repository=team/app total=2 copied=1 skipped=1 failed=0"} {
		if !strings.Contains(logs, w) {
			t.Errorf("logs lack %q:\n%s", w, logs)
		}
	}

	// A second run finds nothing to do.
	e.logs = &syncBuffer{}
	sum = e.run(nil)
	if sum.Copied != 0 || sum.Skipped != 3 {
		t.Errorf("second run = %+v", sum.Counts)
	}
}

func TestDryRun(t *testing.T) {
	e := newEnv(t)
	e.pushImage(e.src, "team/app:1.0")
	e.pushImage(e.src, "team/app:1.1")
	e.pushImage(e.dst, "team/app:1.0")

	sum := e.run(func(en *Engine) { en.DryRun = true })
	if sum.WouldCopy != 1 || sum.Skipped != 1 || sum.Copied != 0 {
		t.Fatalf("dry run counts = %+v", sum.Counts)
	}
	if e.digest(e.dst, "team/app:1.1") != "" {
		t.Error("dry run wrote to the destination")
	}
	if !strings.Contains(e.logs.String(), "would copy image=team/app:1.1") {
		t.Errorf("logs:\n%s", e.logs)
	}
}

func TestDigestCompareAndForce(t *testing.T) {
	e := newEnv(t)
	e.pushImage(e.src, "team/app:1.0")
	e.pushImage(e.src, "team/app:same")
	e.pushImage(e.dst, "team/app:1.0") // drifted
	desc, _ := remote.Get(e.ref(e.src, "team/app:same"))
	if err := remote.Write(e.ref(e.dst, "team/app:same"), mustImage(t, desc)); err != nil {
		t.Fatal(err)
	}

	sum := e.run(func(en *Engine) { en.Plan = plan.Options{CompareDigest: true} })
	if sum.Skipped != 2 || sum.Copied != 0 {
		t.Fatalf("digest compare counts = %+v", sum.Counts)
	}
	logs := e.logs.String()
	if !strings.Contains(logs, "WARN  skipped image=team/app:1.0") || !strings.Contains(logs, "reason=differs") {
		t.Errorf("drift should be logged as a warning:\n%s", logs)
	}
	if !strings.Contains(logs, "reason=up-to-date") {
		t.Errorf("logs:\n%s", logs)
	}

	sum = e.run(func(en *Engine) { en.Plan = plan.Options{Force: true} })
	if sum.Copied != 1 || sum.Skipped != 1 {
		t.Fatalf("force counts = %+v", sum.Counts)
	}
	if e.digest(e.dst, "team/app:1.0") != e.digest(e.src, "team/app:1.0") {
		t.Error("force did not overwrite the drifted tag")
	}
}

func withSubject(t *testing.T, img v1.Image, subject name.Digest) v1.Image {
	t.Helper()
	desc, err := remote.Head(subject)
	if err != nil {
		t.Fatal(err)
	}
	img = mutate.MediaType(img, types.OCIManifestSchema1)
	img = mutate.ConfigMediaType(img, "application/vnd.example.sbom.v1+json")
	return mutate.Subject(img, *desc).(v1.Image)
}

func mustImage(t *testing.T, d *remote.Descriptor) v1.Image {
	img, err := d.Image()
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func TestMultiArchIndexKeepsDigest(t *testing.T) {
	e := newEnv(t)
	idx, err := random.Index(128, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.WriteIndex(e.ref(e.src, "team/multi:1.0"), idx); err != nil {
		t.Fatal(err)
	}
	sum := e.run(nil)
	if sum.Copied != 1 {
		t.Fatalf("counts = %+v\n%s", sum.Counts, e.logs)
	}
	want, _ := idx.Digest()
	if got := e.digest(e.dst, "team/multi:1.0"); got != want.String() {
		t.Fatalf("index digest = %s, want %s", got, want)
	}
	m, _ := idx.IndexManifest()
	for _, child := range m.Manifests {
		if e.digest(e.dst, "team/multi@"+child.Digest.String()) == "" {
			t.Errorf("child manifest %s missing", child.Digest)
		}
	}
}

func TestFiltersAndPrefix(t *testing.T) {
	e := newEnv(t)
	e.pushImage(e.src, "team/app:1.0.0")
	e.pushImage(e.src, "team/app:1.0.0-rc1")
	e.pushImage(e.src, "other/app:1.0.0")
	e.pushImage(e.src, "acr/tasks/logs:1")

	repos, _ := filter.New([]string{"team/**", "acr/**"}, []string{"acr/tasks**"})
	tags, _ := filter.New([]string{`regex:^\d+\.\d+\.\d+$`}, nil)
	sum := e.run(func(en *Engine) {
		en.Repositories, en.Tags = repos, tags
		en.DestinationPrefix = "released/"
	})
	if sum.Repositories != 1 || sum.Copied != 1 || sum.Total != 1 {
		t.Fatalf("summary = %+v\n%s", sum, e.logs)
	}
	if e.digest(e.dst, "released/team/app:1.0.0") == "" {
		t.Error("prefixed copy missing")
	}
	if !strings.Contains(e.logs.String(), "destination=released/team/app:1.0.0") {
		t.Errorf("logs:\n%s", e.logs)
	}
}

func TestRepositoryFailureIsCounted(t *testing.T) {
	e := newEnv(t)
	e.src = newRegistry(t, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/v2/team/broken/tags/list") {
				http.Error(w, "boom", http.StatusBadRequest)
				return
			}
			h.ServeHTTP(w, r)
		})
	})
	e.pushImage(e.src, "team/broken:1")
	e.pushImage(e.src, "team/fine:1")
	sum := e.run(nil)
	if sum.Copied != 1 || sum.Failed != 1 || sum.RepositoryErrors != 1 {
		t.Fatalf("summary = %+v\n%s", sum, e.logs)
	}
	if !strings.Contains(e.logs.String(), "repository failed repository=team/broken") {
		t.Errorf("logs:\n%s", e.logs)
	}
}

func TestSourceUnavailable(t *testing.T) {
	e := newEnv(t)
	e.src = newRegistry(t, func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v2/" {
				return
			}
			http.Error(w, "nope", http.StatusForbidden)
		})
	})
	if _, err := e.engine(nil).Run(context.Background()); err == nil {
		t.Fatal("expected an error when the catalog cannot be listed")
	}
}

type fakeGate struct{ allow map[string]bool }

func (f fakeGate) Verify(_ context.Context, d name.Digest, _ []remote.Option) (gate.Verdict, error) {
	if f.allow[d.RepositoryStr()] {
		return gate.Verdict{Allowed: true}, nil
	}
	return gate.Verdict{Reason: "unsigned"}, nil
}

func TestGateRejects(t *testing.T) {
	e := newEnv(t)
	e.pushImage(e.src, "team/good:1")
	e.pushImage(e.src, "team/bad:1")
	sum := e.run(func(en *Engine) { en.Gate = fakeGate{allow: map[string]bool{"team/good": true}} })
	if sum.Copied != 1 || sum.Rejected != 1 {
		t.Fatalf("summary = %+v\n%s", sum, e.logs)
	}
	if e.digest(e.dst, "team/bad:1") != "" {
		t.Error("a rejected image was copied")
	}
	if !strings.Contains(e.logs.String(), "rejected image=team/bad:1") {
		t.Errorf("logs:\n%s", e.logs)
	}
}

func TestGateCopiesSignatures(t *testing.T) {
	e := newEnv(t)
	signer, err := testutil.NewSigner()
	if err != nil {
		t.Fatal(err)
	}
	d := e.pushImage(e.src, "team/app:1.0")
	e.pushImage(e.src, "team/app:unsigned")
	subject, _ := name.NewDigest(e.src+"/team/app@"+d.String(), name.Insecure)
	if err := signer.Sign(subject); err != nil {
		t.Fatal(err)
	}
	if err := signer.AttestProvenance(subject, "https://github.com/contoso/app", "refs/heads/main"); err != nil {
		t.Fatal(err)
	}
	// An OCI 1.1 referrer, as cosign v3 and other tools attach them.
	art, _ := random.Image(64, 1)
	sbom := withSubject(t, art, subject)
	sd, _ := sbom.Digest()
	if err := remote.Write(e.ref(e.src, "team/app@"+sd.String()), sbom); err != nil {
		t.Fatal(err)
	}

	pemBytes, _ := signer.PublicKeyPEM()
	keyPath := filepath.Join(t.TempDir(), "cosign.pub")
	if err := os.WriteFile(keyPath, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	v, err := gate.NewCosign(config.Gate{Enabled: true, Key: keyPath, IgnoreTlog: true,
		Provenance: config.Provenance{Required: true, SourceRef: "refs/heads/main"}})
	if err != nil {
		t.Fatal(err)
	}

	sum := e.run(func(en *Engine) { en.Gate = v; en.CopySignatures = true })
	if sum.Copied != 1 || sum.Rejected != 1 || sum.Total != 2 {
		t.Fatalf("summary = %+v\n%s", sum, e.logs)
	}
	hex := strings.TrimPrefix(d.String(), "sha256:")
	for _, tag := range []string{"sha256-" + hex + ".sig", "sha256-" + hex + ".att"} {
		if e.digest(e.dst, "team/app:"+tag) == "" {
			t.Errorf("attachment %s not copied", tag)
		}
	}
	if e.digest(e.dst, "team/app@"+sd.String()) == "" {
		t.Error("OCI referrer not copied")
	}
	if !strings.Contains(e.logs.String(), "signatures=3") {
		t.Errorf("logs:\n%s", e.logs)
	}
	// The promoted copy verifies in the destination too.
	dstSubject, _ := name.NewDigest(e.dst+"/team/app@"+d.String(), name.Insecure)
	verdict, err := v.Verify(context.Background(), dstSubject, nil)
	if err != nil || !verdict.Allowed {
		t.Errorf("destination verification = %+v, %v", verdict, err)
	}
}
