// Package config defines acr-promoter's configuration, its defaults and its
// validation rules. Values are layered with the precedence
// flags > environment variables > config file > defaults (see Load).
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/walkerrandolphsmith/acr-promoter/internal/filter"
)

// Authentication modes for a registry.
const (
	// AuthWorkloadIdentity authenticates as the pod's workload identity (a
	// user-assigned managed identity or app registration in the cluster's own
	// tenant) and exchanges the Entra token for a registry token.
	AuthWorkloadIdentity = "workload-identity"
	// AuthFederatedApp authenticates as an app registration in another tenant
	// by presenting the pod's projected service account token as a client
	// assertion, then exchanges the Entra token for a registry token.
	AuthFederatedApp = "federated-app"
	// AuthAzureDefault uses the Azure SDK's default credential chain (Azure
	// CLI, environment, managed identity). Intended for running locally.
	AuthAzureDefault = "azure-default"
	// AuthStatic uses a fixed username and password. Intended for local
	// testing and for non-Azure registries.
	AuthStatic = "static"
	// AuthAnonymous sends no credentials.
	AuthAnonymous = "anonymous"
)

// Comparison modes that decide whether an existing destination tag is up to date.
const (
	// CompareTag treats any existing destination tag as up to date.
	CompareTag = "tag"
	// CompareDigest treats an existing destination tag as up to date only if
	// it points at the same digest as the source tag.
	CompareDigest = "digest"
)

// Log formats.
const (
	LogText = "text"
	LogJSON = "json"
)

// Supported Azure clouds.
const (
	CloudPublic     = "AzurePublic"
	CloudChina      = "AzureChina"
	CloudGovernment = "AzureGovernment"
)

// Config is the complete runtime configuration.
type Config struct {
	Source       Registry `json:"source"`
	Destination  Registry `json:"destination"`
	Azure        Azure    `json:"azure"`
	Repositories Filter   `json:"repositories"`
	Tags         Filter   `json:"tags"`

	// DryRun reports what would be copied without writing to the destination.
	DryRun bool `json:"dryRun"`
	// Force copies tags that already exist in the destination even when they
	// point at a different digest.
	Force bool `json:"force"`
	// Compare is "tag" or "digest"; see CompareTag and CompareDigest.
	Compare string `json:"compare"`
	// Concurrency bounds both the repositories listed in parallel and the
	// images copied in parallel.
	Concurrency int `json:"concurrency"`
	// Retries is the number of attempts for a failing registry request.
	Retries int `json:"retries"`
	// Timeout bounds the whole run; zero means no limit.
	Timeout Duration `json:"timeout"`

	Log  Log  `json:"log"`
	Gate Gate `json:"gate"`
}

// Registry describes one side of the promotion.
type Registry struct {
	// Registry is the login server, for example example-dev.azurecr.io.
	Registry string `json:"registry"`
	// Auth is one of the Auth* modes.
	Auth string `json:"auth"`
	// TenantID is the Entra tenant that issues the token for this registry.
	TenantID string `json:"tenantId,omitempty"`
	// ClientID is the managed identity or app registration client ID.
	ClientID string `json:"clientId,omitempty"`
	// TokenFile is the projected service account token presented to Entra.
	TokenFile string `json:"tokenFile,omitempty"`
	// Username and Password are used by the static mode.
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	// PasswordFile is read when Password is empty.
	PasswordFile string `json:"passwordFile,omitempty"`
	// Insecure talks plain HTTP to the registry. Local testing only.
	Insecure bool `json:"insecure,omitempty"`
	// RepositoryPrefix is prepended to repository names in the destination.
	RepositoryPrefix string `json:"repositoryPrefix,omitempty"`
}

// Azure holds settings shared by the Entra-based modes.
type Azure struct {
	// Cloud is AzurePublic, AzureChina or AzureGovernment.
	Cloud string `json:"cloud"`
	// TokenScope overrides the Entra scope requested before the registry
	// token exchange. The default is the cloud's Resource Manager scope.
	TokenScope string `json:"tokenScope,omitempty"`
}

// Filter selects names by glob or regular expression. A name is selected when
// it matches at least one include pattern (or Include is empty) and no
// exclude pattern.
type Filter struct {
	Include []string `json:"include"`
	Exclude []string `json:"exclude"`
}

// Log controls operational output.
type Log struct {
	// Format is "text" or "json".
	Format string `json:"format"`
	// Level is debug, info, warn or error.
	Level string `json:"level"`
	// Skipped writes a line for each tag that is already in the destination.
	Skipped bool `json:"skipped"`
}

// Gate is the optional signature gate.
type Gate struct {
	Enabled bool `json:"enabled"`
	// Key is the path to a PEM public key for key-based verification.
	Key string `json:"key,omitempty"`
	// Keyless identity: the certificate issuer (OIDC provider) and identity
	// (certificate subject), each as an exact value or a regular expression.
	Issuer         string `json:"issuer,omitempty"`
	IssuerRegexp   string `json:"issuerRegexp,omitempty"`
	Identity       string `json:"identity,omitempty"`
	IdentityRegexp string `json:"identityRegexp,omitempty"`
	// TrustedRoot is the path to a Sigstore trusted_root.json. When empty
	// the public-good Sigstore root is fetched through TUF.
	TrustedRoot string `json:"trustedRoot,omitempty"`
	// IgnoreTlog skips transparency log verification. Only meaningful for
	// key-based signatures made without a transparency log.
	IgnoreTlog bool `json:"ignoreTlog,omitempty"`
	// Provenance optionally requires a signed SLSA provenance attestation.
	Provenance Provenance `json:"provenance"`
	// FailOnReject makes rejected images fail the run (exit code 1).
	FailOnReject bool `json:"failOnReject"`
	// CopySignatures copies the image's signatures and attestations
	// (cosign tags and OCI referrers) along with an approved image.
	CopySignatures bool `json:"copySignatures"`
}

// Provenance configures the provenance requirement of the gate.
type Provenance struct {
	Required bool `json:"required"`
	// SourceRef is the source ref the provenance must record, for example
	// refs/heads/main.
	SourceRef string `json:"sourceRef,omitempty"`
	// SourceRepository optionally pins the source repository URI, for
	// example https://github.com/contoso/app.
	SourceRepository string `json:"sourceRepository,omitempty"`
}

// Keyless reports whether the gate is configured for keyless verification.
func (g Gate) Keyless() bool {
	return g.Issuer != "" || g.IssuerRegexp != "" || g.Identity != "" || g.IdentityRegexp != ""
}

// Duration is a time.Duration that reads and writes strings such as "30m".
type Duration time.Duration

// MarshalJSON writes the duration as a string.
func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(time.Duration(d).String())
}

// UnmarshalJSON reads "30m" style strings and plain integer seconds.
func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		var n int64
		if err2 := json.Unmarshal(b, &n); err2 != nil {
			return fmt.Errorf("duration must be a string such as \"30m\": %w", err)
		}
		*d = Duration(time.Duration(n) * time.Second)
		return nil
	}
	v, err := parseDuration(s)
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}

func parseDuration(s string) (time.Duration, error) {
	if s == "" || s == "0" {
		return 0, nil
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("invalid duration %q (use values such as 30m or 1h)", s)
	}
	return v, nil
}

// Default returns the configuration used when nothing overrides it.
func Default() Config {
	return Config{
		Source:       Registry{Auth: AuthFederatedApp},
		Destination:  Registry{Auth: AuthWorkloadIdentity},
		Azure:        Azure{Cloud: CloudPublic},
		Repositories: Filter{Exclude: []string{"acr/tasks**"}},
		Compare:      CompareTag,
		Concurrency:  4,
		Retries:      3,
		Log:          Log{Format: LogText, Level: "info", Skipped: true},
		Gate:         Gate{CopySignatures: true},
	}
}

// Validate reports every problem in the configuration at once.
func (c *Config) Validate() error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	validateRegistry := func(side string, r Registry) {
		if r.Registry == "" {
			example := "example-dev.azurecr.io"
			if side == "destination" {
				example = "example-prod.azurecr.io"
			}
			add("%s.registry is required (the login server, for example %s)", side, example)
		} else if strings.Contains(r.Registry, "/") {
			add("%s.registry must be a host name without scheme or path, got %q", side, r.Registry)
		}
		switch r.Auth {
		case AuthWorkloadIdentity:
			if r.ClientID == "" {
				add("%s.clientId is required for auth %q (or set AZURE_CLIENT_ID)", side, r.Auth)
			}
			if r.TenantID == "" {
				add("%s.tenantId is required for auth %q (or set AZURE_TENANT_ID)", side, r.Auth)
			}
			if r.TokenFile == "" {
				add("%s.tokenFile is required for auth %q (or set AZURE_FEDERATED_TOKEN_FILE)", side, r.Auth)
			}
		case AuthFederatedApp:
			if r.ClientID == "" {
				add("%s.clientId is required for auth %q: the client ID of the app registration in the %s tenant", side, r.Auth, side)
			}
			if r.TenantID == "" {
				add("%s.tenantId is required for auth %q: the tenant that owns the %s registry", side, r.Auth, side)
			}
			if r.TokenFile == "" {
				add("%s.tokenFile is required for auth %q (or set AZURE_FEDERATED_TOKEN_FILE)", side, r.Auth)
			}
		case AuthStatic:
			if r.Username == "" {
				add("%s.username is required for auth %q", side, r.Auth)
			}
			if r.Password == "" && r.PasswordFile == "" {
				add("%s.password or %s.passwordFile is required for auth %q", side, side, r.Auth)
			}
		case AuthAzureDefault, AuthAnonymous:
		default:
			add("%s.auth must be one of %s, %s, %s, %s or %s, got %q", side,
				AuthWorkloadIdentity, AuthFederatedApp, AuthAzureDefault, AuthStatic, AuthAnonymous, r.Auth)
		}
	}
	validateRegistry("source", c.Source)
	validateRegistry("destination", c.Destination)
	if c.Source.RepositoryPrefix != "" {
		add("source.repositoryPrefix is not supported; use destination.repositoryPrefix")
	}
	if c.Source.Registry != "" && c.Source.Registry == c.Destination.Registry && c.Destination.RepositoryPrefix == "" {
		add("source.registry and destination.registry are the same (%s); set destination.repositoryPrefix to promote within one registry", c.Source.Registry)
	}
	if p := c.Destination.RepositoryPrefix; p != "" && (strings.HasPrefix(p, "/") || strings.Contains(p, "//")) {
		add("destination.repositoryPrefix %q must not start with / or contain //", p)
	}

	switch c.Azure.Cloud {
	case CloudPublic, CloudChina, CloudGovernment:
	default:
		add("azure.cloud must be %s, %s or %s, got %q", CloudPublic, CloudChina, CloudGovernment, c.Azure.Cloud)
	}

	if _, err := filter.New(c.Repositories.Include, c.Repositories.Exclude); err != nil {
		add("repositories: %w", err)
	}
	if _, err := filter.New(c.Tags.Include, c.Tags.Exclude); err != nil {
		add("tags: %w", err)
	}

	if c.Compare != CompareTag && c.Compare != CompareDigest {
		add("compare must be %q or %q, got %q", CompareTag, CompareDigest, c.Compare)
	}
	if c.Concurrency < 1 || c.Concurrency > 256 {
		add("concurrency must be between 1 and 256, got %d", c.Concurrency)
	}
	if c.Retries < 1 || c.Retries > 20 {
		add("retries must be between 1 and 20, got %d", c.Retries)
	}
	if c.Timeout < 0 {
		add("timeout must not be negative")
	}

	if c.Log.Format != LogText && c.Log.Format != LogJSON {
		add("log.format must be %q or %q, got %q", LogText, LogJSON, c.Log.Format)
	}
	switch strings.ToLower(c.Log.Level) {
	case "debug", "info", "warn", "error":
	default:
		add("log.level must be debug, info, warn or error, got %q", c.Log.Level)
	}

	if c.Gate.Enabled {
		g := c.Gate
		switch {
		case g.Key != "" && g.Keyless():
			add("gate: set either gate.key or the keyless identity (gate.issuer/gate.identity), not both")
		case g.Key == "" && !g.Keyless():
			add("gate.enabled requires gate.key (key-based) or gate.issuer and gate.identity (keyless)")
		case g.Keyless():
			if g.Issuer == "" && g.IssuerRegexp == "" {
				add("gate: keyless verification requires gate.issuer or gate.issuerRegexp")
			}
			if g.Identity == "" && g.IdentityRegexp == "" {
				add("gate: keyless verification requires gate.identity or gate.identityRegexp")
			}
			if g.Issuer != "" && g.IssuerRegexp != "" {
				add("gate: set gate.issuer or gate.issuerRegexp, not both")
			}
			if g.Identity != "" && g.IdentityRegexp != "" {
				add("gate: set gate.identity or gate.identityRegexp, not both")
			}
			if g.IgnoreTlog {
				add("gate.ignoreTlog applies only to key-based verification")
			}
		}
		for name, re := range map[string]string{"gate.issuerRegexp": g.IssuerRegexp, "gate.identityRegexp": g.IdentityRegexp} {
			if re != "" {
				if _, err := filter.CompileRegexp(re); err != nil {
					add("%s: %w", name, err)
				}
			}
		}
		if (g.Provenance.SourceRef != "" || g.Provenance.SourceRepository != "") && !g.Provenance.Required {
			add("gate.provenance.sourceRef and sourceRepository require gate.provenance.required")
		}
	} else if c.Gate.Provenance.Required {
		add("gate.provenance.required requires gate.enabled")
	}

	return errors.Join(errs...)
}

// Redacted returns a copy that is safe to print.
func (c Config) Redacted() Config {
	if c.Source.Password != "" {
		c.Source.Password = "<redacted>"
	}
	if c.Destination.Password != "" {
		c.Destination.Password = "<redacted>"
	}
	return c
}
