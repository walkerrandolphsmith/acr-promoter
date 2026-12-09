package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/google/go-containerregistry/pkg/authn"
)

// ACRUsername is the fixed user name ACR expects alongside a refresh token.
const ACRUsername = "00000000-0000-0000-0000-000000000000"

// refreshMargin renews the ACR refresh token this long before it expires.
const refreshMargin = 10 * time.Minute

// defaultRefreshLifetime is assumed when a refresh token carries no readable
// expiry. ACR refresh tokens currently last three hours.
const defaultRefreshLifetime = time.Hour

// ACR is an authn.Authenticator that trades an Entra access token for an ACR
// refresh token and renews it before it expires. It is safe for concurrent
// use.
type ACR struct {
	// Registry is the login server, for example example-prod.azurecr.io.
	Registry string
	// Scheme is https, or http for local testing.
	Scheme string
	// TenantID is sent with the exchange so ACR validates the token against
	// the right tenant.
	TenantID string
	// Credential issues the Entra access token.
	Credential azcore.TokenCredential
	// Scope is the Entra scope to request.
	Scope string
	// HTTPClient performs the exchange. Nil means http.DefaultClient.
	HTTPClient *http.Client

	now     func() time.Time
	mu      sync.Mutex
	refresh string
	expires time.Time
}

var _ authn.ContextAuthenticator = (*ACR)(nil)

// Authorization implements authn.Authenticator.
func (a *ACR) Authorization() (*authn.AuthConfig, error) {
	return a.AuthorizationContext(context.Background())
}

// AuthorizationContext implements authn.ContextAuthenticator.
func (a *ACR) AuthorizationContext(ctx context.Context) (*authn.AuthConfig, error) {
	token, err := a.RefreshToken(ctx)
	if err != nil {
		return nil, err
	}
	return &authn.AuthConfig{Username: ACRUsername, IdentityToken: token}, nil
}

// RefreshToken returns a cached ACR refresh token, exchanging a new Entra
// token when the cached one is missing or close to expiry.
func (a *ACR) RefreshToken(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now
	if a.now != nil {
		now = a.now
	}
	if a.refresh != "" && now().Add(refreshMargin).Before(a.expires) {
		return a.refresh, nil
	}

	at, err := a.Credential.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{a.Scope}})
	if err != nil {
		return "", fmt.Errorf("getting Entra token for %s: %w", a.Registry, err)
	}
	refresh, err := a.exchange(ctx, at.Token)
	if err != nil {
		return "", err
	}
	exp, ok := jwtExpiry(refresh)
	if !ok {
		exp = now().Add(defaultRefreshLifetime)
	}
	a.refresh, a.expires = refresh, exp
	return refresh, nil
}

// exchange posts the Entra token to /oauth2/exchange and returns the ACR
// refresh token.
func (a *ACR) exchange(ctx context.Context, accessToken string) (string, error) {
	scheme := a.Scheme
	if scheme == "" {
		scheme = "https"
	}
	form := url.Values{
		"grant_type":   {"access_token"},
		"service":      {a.Registry},
		"access_token": {accessToken},
	}
	if a.TenantID != "" {
		form.Set("tenant", a.TenantID)
	}
	endpoint := scheme + "://" + a.Registry + "/oauth2/exchange"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	client := a.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("registry token exchange at %s: %w", endpoint, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("registry token exchange at %s: reading response: %w", endpoint, err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("registry token exchange at %s: HTTP %d: %s%s",
			endpoint, resp.StatusCode, strings.TrimSpace(string(body)), exchangeHint(resp.StatusCode))
	}
	var out struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.RefreshToken == "" {
		return "", fmt.Errorf("registry token exchange at %s: response has no refresh_token", endpoint)
	}
	return out.RefreshToken, nil
}

func exchangeHint(status int) string {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return " (check that the identity has a role such as AcrPull or AcrPush on this registry, and that the tenant ID is the registry's tenant)"
	case http.StatusNotFound:
		return " (is this an Azure Container Registry login server?)"
	}
	return ""
}

// jwtExpiry reads the exp claim of a JWT without verifying it. The token is
// only inspected to schedule renewal; the registry verifies it.
func jwtExpiry(token string) (time.Time, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, false
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil || claims.Exp == 0 {
		return time.Time{}, false
	}
	return time.Unix(claims.Exp, 0), true
}
