package config

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func writeFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const validFile = `
source:
  registry: example-dev.azurecr.io
  tenantId: 11111111-1111-1111-1111-111111111111
  clientId: 22222222-2222-2222-2222-222222222222
destination:
  registry: example-prod.azurecr.io
  clientId: 33333333-3333-3333-3333-333333333333
  tenantId: 44444444-4444-4444-4444-444444444444
repositories:
  include: ["team/**"]
concurrency: 8
timeout: 30m
`

func TestDefaults(t *testing.T) {
	c := Default()
	if c.Source.Auth != AuthFederatedApp || c.Destination.Auth != AuthWorkloadIdentity {
		t.Errorf("unexpected default auth modes %q/%q", c.Source.Auth, c.Destination.Auth)
	}
	if c.DryRun || c.Force || c.Gate.Enabled {
		t.Error("dry run, force and the gate must be off by default")
	}
	if c.Compare != CompareTag || c.Concurrency != 4 || c.Log.Format != LogText {
		t.Errorf("unexpected defaults: %+v", c)
	}
}

func TestPrecedence(t *testing.T) {
	file := writeFile(t, validFile)
	e := env(map[string]string{
		"ACR_PROMOTER_CONCURRENCY":            "6",
		"ACR_PROMOTER_LOG_FORMAT":             "json",
		"ACR_PROMOTER_DRY_RUN":                "true",
		"ACR_PROMOTER_TAGS_EXCLUDE":           "*-rc*, latest",
		"AZURE_FEDERATED_TOKEN_FILE":          "/var/run/secrets/azure/tokens/azure-identity-token",
		"ACR_PROMOTER_DESTINATION_REGISTRY":   "",
		"ACR_PROMOTER_SOURCE_REPOSITORY_NONE": "ignored",
	})
	cfg, res, err := Load([]string{"--config", file, "--concurrency=2", "--dry-run=false", "--compare", "digest"}, e, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if res.File != file {
		t.Errorf("File = %q", res.File)
	}
	if cfg.Concurrency != 2 {
		t.Errorf("flag should beat env and file: concurrency = %d", cfg.Concurrency)
	}
	if cfg.DryRun {
		t.Error("flag --dry-run=false should beat env")
	}
	if cfg.Log.Format != LogJSON {
		t.Errorf("env should beat default: log.format = %q", cfg.Log.Format)
	}
	if cfg.Compare != CompareDigest {
		t.Errorf("compare = %q", cfg.Compare)
	}
	if got := strings.Join(cfg.Tags.Exclude, "|"); got != "*-rc*|latest" {
		t.Errorf("tags.exclude = %q", got)
	}
	if cfg.Destination.Registry != "example-prod.azurecr.io" {
		t.Errorf("an empty env var must not override the file: %q", cfg.Destination.Registry)
	}
	if time.Duration(cfg.Timeout) != 30*time.Minute {
		t.Errorf("timeout = %v", time.Duration(cfg.Timeout))
	}
	if cfg.Source.TokenFile == "" || cfg.Destination.TokenFile == "" {
		t.Error("token files should default to AZURE_FEDERATED_TOKEN_FILE")
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestConfigFileFromEnv(t *testing.T) {
	file := writeFile(t, validFile)
	cfg, _, err := Load(nil, env(map[string]string{ConfigFileEnv: file}), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Concurrency != 8 {
		t.Errorf("file value not applied: %d", cfg.Concurrency)
	}
}

func TestWorkloadIdentityEnvFallback(t *testing.T) {
	cfg, _, err := Load([]string{"--destination-registry", "example-prod.azurecr.io"}, env(map[string]string{
		"AZURE_CLIENT_ID":            "cid",
		"AZURE_TENANT_ID":            "tid",
		"AZURE_FEDERATED_TOKEN_FILE": "/token",
	}), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	d := cfg.Destination
	if d.ClientID != "cid" || d.TenantID != "tid" || d.TokenFile != "/token" {
		t.Errorf("workload identity env not applied: %+v", d)
	}
	if cfg.Source.ClientID != "" || cfg.Source.TenantID != "" {
		t.Error("the source app registration must not inherit the pod's own client or tenant ID")
	}
}

func TestLoadErrors(t *testing.T) {
	tests := []struct {
		name string
		args []string
		env  map[string]string
		file string
		want string
	}{
		{"unknown flag", []string{"--nope"}, nil, "", "flag provided but not defined"},
		{"bad bool env", nil, map[string]string{"ACR_PROMOTER_FORCE": "maybe"}, "", "ACR_PROMOTER_FORCE"},
		{"bad int flag", []string{"--concurrency", "many"}, nil, "", "--concurrency"},
		{"bad duration", []string{"--timeout", "soon"}, nil, "", "invalid duration"},
		{"unknown file key", nil, nil, "sourc:\n  registry: x\n", "unknown field"},
		{"missing file", []string{"--config", "/does/not/exist.yaml"}, nil, "", "reading config file"},
		{"positional args", []string{"extra"}, nil, "", "unexpected arguments"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := tt.args
			if tt.file != "" {
				args = append(args, "--config", writeFile(t, tt.file))
			}
			_, _, err := Load(args, env(tt.env), io.Discard)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func valid() Config {
	c := Default()
	c.Source = Registry{Registry: "example-dev.azurecr.io", Auth: AuthFederatedApp, TenantID: "t", ClientID: "c", TokenFile: "/token"}
	c.Destination = Registry{Registry: "example-prod.azurecr.io", Auth: AuthWorkloadIdentity, TenantID: "t2", ClientID: "c2", TokenFile: "/token"}
	return c
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Config)
		want   []string
	}{
		{"valid", func(*Config) {}, nil},
		{"missing registries", func(c *Config) { c.Source.Registry = ""; c.Destination.Registry = "" },
			[]string{"source.registry is required", "destination.registry is required"}},
		{"registry with scheme", func(c *Config) { c.Source.Registry = "https://example-dev.azurecr.io" }, []string{"without scheme"}},
		{"federated app needs ids", func(c *Config) { c.Source.ClientID = ""; c.Source.TenantID = "" },
			[]string{"source.clientId is required", "source.tenantId is required"}},
		{"workload identity needs token", func(c *Config) { c.Destination.TokenFile = "" }, []string{"destination.tokenFile"}},
		{"static needs credentials", func(c *Config) { c.Source = Registry{Registry: "localhost:5000", Auth: AuthStatic} },
			[]string{"source.username", "source.password"}},
		{"anonymous ok", func(c *Config) { c.Source = Registry{Registry: "localhost:5000", Auth: AuthAnonymous} }, nil},
		{"bad auth", func(c *Config) { c.Source.Auth = "magic" }, []string{"source.auth must be one of"}},
		{"same registry", func(c *Config) { c.Destination.Registry = c.Source.Registry }, []string{"are the same"}},
		{"same registry with prefix ok", func(c *Config) {
			c.Destination.Registry = c.Source.Registry
			c.Destination.RepositoryPrefix = "released/"
		}, nil},
		{"bad cloud", func(c *Config) { c.Azure.Cloud = "Mars" }, []string{"azure.cloud"}},
		{"bad pattern", func(c *Config) { c.Tags.Include = []string{"regex:("} }, []string{"tags: include"}},
		{"bad compare", func(c *Config) { c.Compare = "name" }, []string{"compare must be"}},
		{"bad concurrency", func(c *Config) { c.Concurrency = 0 }, []string{"concurrency"}},
		{"bad log", func(c *Config) { c.Log.Format = "xml"; c.Log.Level = "loud" }, []string{"log.format", "log.level"}},
		{"gate without verifier", func(c *Config) { c.Gate.Enabled = true }, []string{"gate.enabled requires"}},
		{"gate key ok", func(c *Config) { c.Gate.Enabled = true; c.Gate.Key = "/cosign.pub" }, nil},
		{"gate key and keyless", func(c *Config) {
			c.Gate.Enabled = true
			c.Gate.Key = "/cosign.pub"
			c.Gate.Issuer = "https://token.actions.githubusercontent.com"
		}, []string{"not both"}},
		{"keyless needs identity", func(c *Config) {
			c.Gate.Enabled = true
			c.Gate.Issuer = "https://token.actions.githubusercontent.com"
		}, []string{"gate.identity"}},
		{"keyless ok", func(c *Config) {
			c.Gate.Enabled = true
			c.Gate.Issuer = "https://token.actions.githubusercontent.com"
			c.Gate.IdentityRegexp = `^https://github\.com/contoso/`
		}, nil},
		{"keyless bad regexp", func(c *Config) {
			c.Gate.Enabled = true
			c.Gate.Issuer = "https://token.actions.githubusercontent.com"
			c.Gate.IdentityRegexp = `(`
		}, []string{"gate.identityRegexp"}},
		{"provenance without gate", func(c *Config) { c.Gate.Provenance.Required = true }, []string{"requires gate.enabled"}},
		{"source ref without required", func(c *Config) {
			c.Gate.Enabled = true
			c.Gate.Key = "/cosign.pub"
			c.Gate.Provenance.SourceRef = "refs/heads/main"
		}, []string{"require gate.provenance.required"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := valid()
			tt.mutate(&c)
			err := c.Validate()
			if len(tt.want) == 0 {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected errors containing %q", tt.want)
			}
			for _, w := range tt.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q does not mention %q", err, w)
				}
			}
		})
	}
}

func TestOptionsAreUnique(t *testing.T) {
	seen := map[string]bool{}
	for _, o := range Options() {
		for _, k := range []string{"key:" + o.Key, "flag:" + o.Flag, "env:" + o.Env} {
			if seen[k] {
				t.Errorf("duplicate %s", k)
			}
			seen[k] = true
		}
	}
	if o := Options()[2]; o.Flag != "source-tenant-id" || o.Env != "ACR_PROMOTER_SOURCE_TENANT_ID" {
		t.Errorf("unexpected naming: %+v", o)
	}
}

func TestRedacted(t *testing.T) {
	c := valid()
	c.Source.Password = "hunter2"
	if r := c.Redacted(); r.Source.Password == "hunter2" {
		t.Error("password not redacted")
	}
	if c.Source.Password != "hunter2" {
		t.Error("Redacted must not modify the original")
	}
}

// TestReadmeDocumentsEveryOption keeps the README's configuration reference
// in step with the option table.
func TestReadmeDocumentsEveryOption(t *testing.T) {
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Skip("README not found:", err)
	}
	readme := string(b)
	for _, o := range Options() {
		row := "| `" + o.Key + "` | `--" + o.Flag + "` | `" + o.Env + "` |"
		if !strings.Contains(readme, row) {
			t.Errorf("README reference lacks a row starting %q", row)
		}
	}
}
