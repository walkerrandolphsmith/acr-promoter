package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	ggcrregistry "github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/walkerrandolphsmith/acr-promoter/internal/config"
)

func registryHost(t *testing.T) string {
	srv := httptest.NewServer(ggcrregistry.New(ggcrregistry.Logger(log.New(io.Discard, "", 0))))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

func push(t *testing.T, ref string) {
	img, _ := random.Image(64, 1)
	r, _ := name.ParseReference(ref, name.Insecure)
	if err := remote.Write(r, img); err != nil {
		t.Fatal(err)
	}
}

func run(t *testing.T, f authFunc, args ...string) (int, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	o := Options{Args: args, Getenv: func(string) string { return "" }, Stdout: &out, Stderr: &errOut}
	if f != nil {
		o.Auth = f
	}
	code := Run(context.Background(), o)
	return code, out.String() + errOut.String()
}

type authFunc func(context.Context, config.Registry) (authn.Authenticator, error)

func (f authFunc) Authenticator(ctx context.Context, r config.Registry) (authn.Authenticator, error) {
	return f(ctx, r)
}

func local(src, dst string, extra ...string) []string {
	return append([]string{
		"--source-registry", src, "--source-auth", "anonymous", "--source-insecure",
		"--destination-registry", dst, "--destination-auth", "anonymous", "--destination-insecure",
		"--retries", "1",
	}, extra...)
}

func TestExitCodes(t *testing.T) {
	src, dst := registryHost(t), registryHost(t)
	push(t, src+"/team/app:1.0")

	if code, out := run(t, nil); code != ExitConfig || !strings.Contains(out, "source.registry is required") {
		t.Errorf("missing config: code=%d out=%s", code, out)
	}
	if code, _ := run(t, nil, "--help"); code != ExitOK {
		t.Errorf("--help: code=%d", code)
	}
	if code, out := run(t, nil, "--version"); code != ExitOK || !strings.Contains(out, "acr-promoter") {
		t.Errorf("--version: code=%d out=%s", code, out)
	}

	code, out := run(t, nil, local(src, dst, "--dry-run")...)
	if code != ExitOK || !strings.Contains(out, "would copy image=team/app:1.0") {
		t.Errorf("dry run: code=%d out=%s", code, out)
	}
	code, out = run(t, nil, local(src, dst)...)
	if code != ExitOK || !strings.Contains(out, "summary repositories=1 total=1 copied=1") {
		t.Errorf("copy: code=%d out=%s", code, out)
	}

	failing := authFunc(func(context.Context, config.Registry) (authn.Authenticator, error) {
		return nil, errors.New("identity has no AcrPull")
	})
	if code, out := run(t, failing, local(src, dst)...); code != ExitFatal || !strings.Contains(out, "authentication failed") {
		t.Errorf("auth failure: code=%d out=%s", code, out)
	}

	if code, out := run(t, nil, local("127.0.0.1:1", dst)...); code != ExitFatal || !strings.Contains(out, "could not start") {
		t.Errorf("unreachable source: code=%d out=%s", code, out)
	}

	code, out = run(t, nil, local(src, dst, "--log-format", "json", "--force", "--compare", "digest")...)
	if code != ExitOK || !strings.Contains(out, `"msg":"summary"`) {
		t.Errorf("json: code=%d out=%s", code, out)
	}
}

func TestPartialFailure(t *testing.T) {
	inner := ggcrregistry.New(ggcrregistry.Logger(log.New(io.Discard, "", 0)))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v2/team/broken/tags/list") {
			http.Error(w, "boom", http.StatusBadRequest)
			return
		}
		inner.ServeHTTP(w, r)
	}))
	defer srv.Close()
	src := strings.TrimPrefix(srv.URL, "http://")
	push(t, src+"/team/broken:1")
	push(t, src+"/team/fine:1")
	code, out := run(t, nil, local(src, registryHost(t))...)
	if code != ExitPartial || !strings.Contains(out, "copied=1") || !strings.Contains(out, "failed=1") {
		t.Errorf("code=%d out=%s", code, out)
	}
}

func TestGateSetupErrorIsConfigError(t *testing.T) {
	src, dst := registryHost(t), registryHost(t)
	code, out := run(t, nil, local(src, dst, "--gate-enabled", "--gate-key", "/does/not/exist.pub", "--gate-ignore-tlog")...)
	if code != ExitConfig || !strings.Contains(out, "gate setup failed") {
		t.Errorf("code=%d out=%s", code, out)
	}
}
