package auth

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/google/go-containerregistry/pkg/authn"

	"github.com/walkerrandolphsmith/acr-promoter/internal/config"
)

type fakeCred struct {
	calls  atomic.Int32
	scopes []string
}

func (f *fakeCred) GetToken(_ context.Context, o policy.TokenRequestOptions) (azcore.AccessToken, error) {
	f.calls.Add(1)
	f.scopes = o.Scopes
	return azcore.AccessToken{Token: "entra-token", ExpiresOn: time.Now().Add(time.Hour)}, nil
}

func jwtWithExp(exp time.Time) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"none"}`)) + "." + enc([]byte(fmt.Sprintf(`{"exp":%d}`, exp.Unix()))) + ".sig"
}

func TestACRExchangeAndCache(t *testing.T) {
	var exchanges atomic.Int32
	exp := time.Now().Add(3 * time.Hour)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth2/exchange" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		_ = r.ParseForm()
		if r.Form.Get("grant_type") != "access_token" || r.Form.Get("access_token") != "entra-token" ||
			r.Form.Get("tenant") != "tenant-a" || r.Form.Get("service") != strings.TrimPrefix(srvURL(r), "http://") {
			http.Error(w, "bad form: "+r.Form.Encode(), http.StatusBadRequest)
			return
		}
		exchanges.Add(1)
		fmt.Fprintf(w, `{"refresh_token":%q}`, jwtWithExp(exp))
	}))
	defer srv.Close()

	cred := &fakeCred{}
	a := &ACR{
		Registry:   strings.TrimPrefix(srv.URL, "http://"),
		Scheme:     "http",
		TenantID:   "tenant-a",
		Credential: cred,
		Scope:      "https://management.azure.com/.default",
	}
	cfg, err := authn.Authorization(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Username != ACRUsername || cfg.IdentityToken == "" {
		t.Fatalf("unexpected auth config %+v", cfg)
	}
	if _, err := a.Authorization(); err != nil {
		t.Fatal(err)
	}
	if n := exchanges.Load(); n != 1 {
		t.Errorf("exchanges = %d, want 1 (the token should be cached)", n)
	}

	// Close to expiry, the token is renewed.
	a.now = func() time.Time { return exp.Add(-5 * time.Minute) }
	if _, err := a.Authorization(); err != nil {
		t.Fatal(err)
	}
	if n := exchanges.Load(); n != 2 {
		t.Errorf("exchanges = %d, want 2 after the token neared expiry", n)
	}
	if cred.calls.Load() != 2 || cred.scopes[0] != "https://management.azure.com/.default" {
		t.Errorf("credential calls=%d scopes=%v", cred.calls.Load(), cred.scopes)
	}
}

func srvURL(r *http.Request) string { return "http://" + r.Host }

func TestACRExchangeErrors(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc
		want    string
	}{
		{"unauthorized", func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, `{"errors":[{"code":"UNAUTHORIZED"}]}`, http.StatusUnauthorized)
		}, "AcrPull or AcrPush"},
		{"no token", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{}`) }, "no refresh_token"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(tt.handler)
			defer srv.Close()
			a := &ACR{Registry: strings.TrimPrefix(srv.URL, "http://"), Scheme: "http", Credential: &fakeCred{}, Scope: "s"}
			_, err := a.Authorization()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestJWTExpiry(t *testing.T) {
	exp := time.Unix(1900000000, 0)
	got, ok := jwtExpiry(jwtWithExp(exp))
	if !ok || !got.Equal(exp) {
		t.Errorf("jwtExpiry = %v %v", got, ok)
	}
	for _, bad := range []string{"", "a.b", "a.!!!.c", "a." + base64.RawURLEncoding.EncodeToString([]byte("{}")) + ".c"} {
		if _, ok := jwtExpiry(bad); ok {
			t.Errorf("jwtExpiry(%q) should fail", bad)
		}
	}
}

func TestFactoryModes(t *testing.T) {
	f := Azure{Cloud: config.Azure{Cloud: config.CloudPublic}}
	ctx := context.Background()

	a, err := f.Authenticator(ctx, config.Registry{Auth: config.AuthAnonymous})
	if err != nil || a != authn.Anonymous {
		t.Fatalf("anonymous: %v %v", a, err)
	}

	a, err = f.Authenticator(ctx, config.Registry{Auth: config.AuthStatic, Username: "u", Password: "p"})
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := a.Authorization()
	if cfg.Username != "u" || cfg.Password != "p" {
		t.Errorf("static: %+v", cfg)
	}

	a, err = f.Authenticator(ctx, config.Registry{
		Auth: config.AuthFederatedApp, Registry: "example-dev.azurecr.io",
		TenantID: "11111111-1111-1111-1111-111111111111", ClientID: "22222222-2222-2222-2222-222222222222", TokenFile: "/nonexistent",
	})
	if err != nil {
		t.Fatal(err)
	}
	acr, ok := a.(*ACR)
	if !ok || acr.Scope != "https://management.core.windows.net/.default" || acr.Scheme != "https" {
		t.Errorf("federated app: %#v", a)
	}

	gov := Azure{Cloud: config.Azure{Cloud: config.CloudGovernment}}
	if s := gov.scope(); s != "https://management.core.usgovcloudapi.net/.default" {
		t.Errorf("government scope = %q", s)
	}
	custom := Azure{Cloud: config.Azure{Cloud: config.CloudPublic, TokenScope: "https://containerregistry.azure.net/.default"}}
	if s := custom.scope(); s != "https://containerregistry.azure.net/.default" {
		t.Errorf("custom scope = %q", s)
	}
}
