// Package auth produces registry authenticators for each configured mode.
//
// The Entra-based modes (workload-identity, federated-app and azure-default)
// obtain a Microsoft Entra access token, exchange it at the registry's
// /oauth2/exchange endpoint for an ACR refresh token, and hand that refresh
// token to go-containerregistry as an identity token. go-containerregistry
// then requests short-lived, scope-limited access tokens from /oauth2/token
// as it needs them. No ARM call is made, so the identity needs only a data
// plane role (AcrPull or AcrPush) on the registry.
package auth

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/cloud"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/google/go-containerregistry/pkg/authn"

	"github.com/walkerrandolphsmith/acr-promoter/internal/config"
)

// Factory builds an authenticator for one side of the promotion. It is the
// seam that lets tests and local runs replace Azure with static credentials.
type Factory interface {
	Authenticator(ctx context.Context, r config.Registry) (authn.Authenticator, error)
}

// Azure is the production Factory.
type Azure struct {
	// Cloud selects the Entra authority and default token scope.
	Cloud config.Azure
	// HTTPClient is used for the registry token exchange. Nil means
	// http.DefaultClient.
	HTTPClient *http.Client
}

// Authenticator implements Factory.
func (a Azure) Authenticator(_ context.Context, r config.Registry) (authn.Authenticator, error) {
	switch r.Auth {
	case config.AuthAnonymous:
		return authn.Anonymous, nil
	case config.AuthStatic:
		password := r.Password
		if password == "" && r.PasswordFile != "" {
			b, err := os.ReadFile(r.PasswordFile)
			if err != nil {
				return nil, fmt.Errorf("reading password file: %w", err)
			}
			password = strings.TrimSpace(string(b))
		}
		return &authn.Basic{Username: r.Username, Password: password}, nil
	}

	cred, err := a.credential(r)
	if err != nil {
		return nil, err
	}
	scheme := "https"
	if r.Insecure {
		scheme = "http"
	}
	return &ACR{
		Registry:   r.Registry,
		Scheme:     scheme,
		TenantID:   r.TenantID,
		Credential: cred,
		Scope:      a.scope(),
		HTTPClient: a.HTTPClient,
	}, nil
}

func (a Azure) cloud() cloud.Configuration {
	switch a.Cloud.Cloud {
	case config.CloudChina:
		return cloud.AzureChina
	case config.CloudGovernment:
		return cloud.AzureGovernment
	default:
		return cloud.AzurePublic
	}
}

// scope is the Entra scope requested before the exchange. ACR accepts Entra
// tokens for Resource Manager, and requesting one needs no role assignment
// on any subscription, so it works for an app registration that holds only
// AcrPull.
func (a Azure) scope() string {
	if a.Cloud.TokenScope != "" {
		return a.Cloud.TokenScope
	}
	aud := a.cloud().Services[cloud.ResourceManager].Audience
	return strings.TrimSuffix(aud, "/") + "/.default"
}

func (a Azure) credential(r config.Registry) (azcore.TokenCredential, error) {
	opts := azcore.ClientOptions{Cloud: a.cloud()}
	switch r.Auth {
	case config.AuthWorkloadIdentity:
		cred, err := azidentity.NewWorkloadIdentityCredential(&azidentity.WorkloadIdentityCredentialOptions{
			ClientOptions: opts,
			ClientID:      r.ClientID,
			TenantID:      r.TenantID,
			TokenFilePath: r.TokenFile,
		})
		if err != nil {
			return nil, fmt.Errorf("workload identity credential: %w", err)
		}
		return cred, nil
	case config.AuthFederatedApp:
		tokenFile := r.TokenFile
		assertion := func(context.Context) (string, error) {
			// Read the file on every call: the kubelet rotates the
			// projected token, and a stale one is rejected by Entra.
			b, err := os.ReadFile(tokenFile)
			if err != nil {
				return "", fmt.Errorf("reading federated token file: %w", err)
			}
			return strings.TrimSpace(string(b)), nil
		}
		cred, err := azidentity.NewClientAssertionCredential(r.TenantID, r.ClientID, assertion,
			&azidentity.ClientAssertionCredentialOptions{ClientOptions: opts})
		if err != nil {
			return nil, fmt.Errorf("federated app credential: %w", err)
		}
		return cred, nil
	case config.AuthAzureDefault:
		cred, err := azidentity.NewDefaultAzureCredential(&azidentity.DefaultAzureCredentialOptions{
			ClientOptions: opts,
			TenantID:      r.TenantID,
		})
		if err != nil {
			return nil, fmt.Errorf("default Azure credential: %w", err)
		}
		return cred, nil
	default:
		return nil, fmt.Errorf("unsupported auth mode %q", r.Auth)
	}
}
