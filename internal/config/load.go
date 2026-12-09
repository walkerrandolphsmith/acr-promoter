package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode"

	"sigs.k8s.io/yaml"
)

// EnvPrefix prefixes every environment variable acr-promoter reads.
const EnvPrefix = "ACR_PROMOTER_"

// ConfigFileEnv names the environment variable that points at a config file.
const ConfigFileEnv = EnvPrefix + "CONFIG"

type kind int

const (
	kindString kind = iota
	kindBool
	kindInt
	kindList
	kindDuration
)

// Option describes one setting and every way to set it.
type Option struct {
	// Key is the dotted path in the config file, for example source.tenantId.
	Key string
	// Flag is the command-line flag without dashes, for example source-tenant-id.
	Flag string
	// Env is the environment variable, for example ACR_PROMOTER_SOURCE_TENANT_ID.
	Env   string
	Usage string
	kind  kind
	ptr   func(*Config) any
}

func opt(key string, k kind, usage string, ptr func(*Config) any) Option {
	f := kebab(key)
	return Option{
		Key:   key,
		Flag:  f,
		Env:   EnvPrefix + strings.ToUpper(strings.ReplaceAll(f, "-", "_")),
		Usage: usage,
		kind:  k,
		ptr:   ptr,
	}
}

// kebab turns "source.tenantId" into "source-tenant-id".
func kebab(key string) string {
	var b strings.Builder
	for i, r := range key {
		switch {
		case r == '.':
			b.WriteByte('-')
		case unicode.IsUpper(r):
			if i > 0 && key[i-1] != '.' {
				b.WriteByte('-')
			}
			b.WriteRune(unicode.ToLower(r))
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func registryOptions(side string, r func(*Config) *Registry) []Option {
	return []Option{
		opt(side+".registry", kindString, "login server of the "+side+" registry, e.g. example.azurecr.io", func(c *Config) any { return &r(c).Registry }),
		opt(side+".auth", kindString, "authentication mode: workload-identity, federated-app, azure-default, static or anonymous", func(c *Config) any { return &r(c).Auth }),
		opt(side+".tenantId", kindString, "Entra tenant ID for the "+side+" registry", func(c *Config) any { return &r(c).TenantID }),
		opt(side+".clientId", kindString, "client ID of the identity used for the "+side+" registry", func(c *Config) any { return &r(c).ClientID }),
		opt(side+".tokenFile", kindString, "projected service account token file (default $AZURE_FEDERATED_TOKEN_FILE)", func(c *Config) any { return &r(c).TokenFile }),
		opt(side+".username", kindString, "username for static auth", func(c *Config) any { return &r(c).Username }),
		opt(side+".password", kindString, "password for static auth (prefer the environment variable or passwordFile)", func(c *Config) any { return &r(c).Password }),
		opt(side+".passwordFile", kindString, "file containing the password for static auth", func(c *Config) any { return &r(c).PasswordFile }),
		opt(side+".insecure", kindBool, "use plain HTTP (local testing only)", func(c *Config) any { return &r(c).Insecure }),
	}
}

// Options lists every setting. The table drives flags, environment variables
// and the configuration reference in the README.
func Options() []Option {
	var o []Option
	o = append(o, registryOptions("source", func(c *Config) *Registry { return &c.Source })...)
	o = append(o, registryOptions("destination", func(c *Config) *Registry { return &c.Destination })...)
	o = append(o,
		opt("destination.repositoryPrefix", kindString, "prefix added to repository names in the destination, e.g. mirror/", func(c *Config) any { return &c.Destination.RepositoryPrefix }),
		opt("azure.cloud", kindString, "Azure cloud: AzurePublic, AzureChina or AzureGovernment", func(c *Config) any { return &c.Azure.Cloud }),
		opt("azure.tokenScope", kindString, "Entra scope requested before the registry token exchange (default: the cloud's Resource Manager scope)", func(c *Config) any { return &c.Azure.TokenScope }),
		opt("repositories.include", kindList, "repositories to promote (comma-separated globs, or regex:<expr>); empty means all", func(c *Config) any { return &c.Repositories.Include }),
		opt("repositories.exclude", kindList, "repositories to leave out (comma-separated globs, or regex:<expr>)", func(c *Config) any { return &c.Repositories.Exclude }),
		opt("tags.include", kindList, "tags to promote (comma-separated globs, or regex:<expr>); empty means all", func(c *Config) any { return &c.Tags.Include }),
		opt("tags.exclude", kindList, "tags to leave out (comma-separated globs, or regex:<expr>)", func(c *Config) any { return &c.Tags.Exclude }),
		opt("dryRun", kindBool, "report what would be copied without writing to the destination", func(c *Config) any { return &c.DryRun }),
		opt("force", kindBool, "overwrite destination tags that point at a different digest", func(c *Config) any { return &c.Force }),
		opt("compare", kindString, "when an existing destination tag counts as up to date: tag (it exists) or digest (same digest)", func(c *Config) any { return &c.Compare }),
		opt("concurrency", kindInt, "repositories listed and images copied in parallel", func(c *Config) any { return &c.Concurrency }),
		opt("retries", kindInt, "attempts for a failing registry request", func(c *Config) any { return &c.Retries }),
		opt("timeout", kindDuration, "limit for the whole run, e.g. 30m (0 means none)", func(c *Config) any { return &c.Timeout }),
		opt("log.format", kindString, "log format: text or json", func(c *Config) any { return &c.Log.Format }),
		opt("log.level", kindString, "log level: debug, info, warn or error", func(c *Config) any { return &c.Log.Level }),
		opt("log.skipped", kindBool, "write a line for each tag already in the destination", func(c *Config) any { return &c.Log.Skipped }),
		opt("gate.enabled", kindBool, "require a valid cosign signature before copying", func(c *Config) any { return &c.Gate.Enabled }),
		opt("gate.key", kindString, "PEM public key file for key-based verification", func(c *Config) any { return &c.Gate.Key }),
		opt("gate.issuer", kindString, "keyless: required certificate OIDC issuer", func(c *Config) any { return &c.Gate.Issuer }),
		opt("gate.issuerRegexp", kindString, "keyless: regular expression for the certificate OIDC issuer", func(c *Config) any { return &c.Gate.IssuerRegexp }),
		opt("gate.identity", kindString, "keyless: required certificate identity (subject)", func(c *Config) any { return &c.Gate.Identity }),
		opt("gate.identityRegexp", kindString, "keyless: regular expression for the certificate identity", func(c *Config) any { return &c.Gate.IdentityRegexp }),
		opt("gate.trustedRoot", kindString, "Sigstore trusted_root.json file (default: public-good Sigstore via TUF)", func(c *Config) any { return &c.Gate.TrustedRoot }),
		opt("gate.ignoreTlog", kindBool, "key-based only: do not require a transparency log entry", func(c *Config) any { return &c.Gate.IgnoreTlog }),
		opt("gate.provenance.required", kindBool, "require a signed SLSA provenance attestation", func(c *Config) any { return &c.Gate.Provenance.Required }),
		opt("gate.provenance.sourceRef", kindString, "source ref the provenance must record, e.g. refs/heads/main", func(c *Config) any { return &c.Gate.Provenance.SourceRef }),
		opt("gate.provenance.sourceRepository", kindString, "source repository the provenance must record, e.g. https://github.com/contoso/app", func(c *Config) any { return &c.Gate.Provenance.SourceRepository }),
		opt("gate.failOnReject", kindBool, "exit non-zero when the gate rejects an image", func(c *Config) any { return &c.Gate.FailOnReject }),
		opt("gate.copySignatures", kindBool, "copy signatures and attestations with each approved image", func(c *Config) any { return &c.Gate.CopySignatures }),
	)
	return o
}

func (o Option) set(c *Config, raw string) error {
	switch p := o.ptr(c).(type) {
	case *string:
		*p = raw
	case *bool:
		v, err := strconv.ParseBool(strings.TrimSpace(raw))
		if err != nil {
			return fmt.Errorf("must be true or false, got %q", raw)
		}
		*p = v
	case *int:
		v, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil {
			return fmt.Errorf("must be an integer, got %q", raw)
		}
		*p = v
	case *[]string:
		*p = splitList(raw)
	case *Duration:
		v, err := parseDuration(strings.TrimSpace(raw))
		if err != nil {
			return err
		}
		*p = Duration(v)
	default:
		return fmt.Errorf("unsupported option type %T", p)
	}
	return nil
}

func splitList(raw string) []string {
	var out []string
	for _, s := range strings.Split(raw, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// Result is what Load returns besides the configuration.
type Result struct {
	// ShowVersion and PrintConfig are informational flags.
	ShowVersion bool
	PrintConfig bool
	// File is the config file that was read, if any.
	File string
}

// ErrHelp is returned when -h or --help was given.
var ErrHelp = flag.ErrHelp

// Load builds the configuration from defaults, a config file, environment
// variables and command-line flags, in increasing order of precedence. getenv
// is usually os.Getenv. It does not validate the result; call Validate.
func Load(args []string, getenv func(string) string, usage io.Writer) (Config, Result, error) {
	var res Result
	options := Options()

	fs := flag.NewFlagSet("acr-promoter", flag.ContinueOnError)
	fs.SetOutput(usage)
	type setFlag struct {
		opt Option
		raw string
	}
	var flagged []setFlag
	for _, o := range options {
		fs.Var(&flagValue{isBool: o.kind == kindBool, record: func(raw string) { flagged = append(flagged, setFlag{o, raw}) }}, o.Flag, o.Usage+" [$"+o.Env+"]")
	}
	configFile := fs.String("config", "", "YAML config file [$"+ConfigFileEnv+"]")
	fs.BoolVar(&res.ShowVersion, "version", false, "print the version and exit")
	fs.BoolVar(&res.PrintConfig, "print-config", false, "print the effective configuration (secrets redacted) and exit")
	fs.Usage = func() {
		fmt.Fprintf(usage, "Usage: acr-promoter [flags]\n\nPromotes container images from a source registry to a destination registry.\nPrecedence: flags > environment variables > config file > defaults.\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return Config{}, res, err
	}
	if fs.NArg() > 0 {
		return Config{}, res, fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}

	cfg := Default()

	res.File = *configFile
	if res.File == "" {
		res.File = getenv(ConfigFileEnv)
	}
	if res.File != "" {
		b, err := os.ReadFile(res.File)
		if err != nil {
			return Config{}, res, fmt.Errorf("reading config file: %w", err)
		}
		if err := yaml.UnmarshalStrict(b, &cfg); err != nil {
			return Config{}, res, fmt.Errorf("parsing config file %s: %w", res.File, err)
		}
	}

	var errs []error
	for _, o := range options {
		if raw, ok := lookup(getenv, o.Env); ok {
			if err := o.set(&cfg, raw); err != nil {
				errs = append(errs, fmt.Errorf("$%s: %w", o.Env, err))
			}
		}
	}
	for _, f := range flagged {
		if err := f.opt.set(&cfg, f.raw); err != nil {
			errs = append(errs, fmt.Errorf("--%s: %w", f.opt.Flag, err))
		}
	}
	if len(errs) > 0 {
		return Config{}, res, errors.Join(errs...)
	}

	applyAzureEnv(&cfg, getenv)
	return cfg, res, nil
}

// applyAzureEnv fills Entra settings from the variables the Azure Workload
// Identity webhook injects into the pod, when they are not set explicitly.
func applyAzureEnv(cfg *Config, getenv func(string) string) {
	for _, r := range []*Registry{&cfg.Source, &cfg.Destination} {
		switch r.Auth {
		case AuthWorkloadIdentity:
			if r.ClientID == "" {
				r.ClientID = getenv("AZURE_CLIENT_ID")
			}
			if r.TenantID == "" {
				r.TenantID = getenv("AZURE_TENANT_ID")
			}
			if r.TokenFile == "" {
				r.TokenFile = getenv("AZURE_FEDERATED_TOKEN_FILE")
			}
		case AuthFederatedApp:
			if r.TokenFile == "" {
				r.TokenFile = getenv("AZURE_FEDERATED_TOKEN_FILE")
			}
		}
	}
}

// lookup treats an empty variable as unset, so that a templated but blank
// value in a manifest does not wipe out a file or default value.
func lookup(getenv func(string) string, key string) (string, bool) {
	v := getenv(key)
	return v, v != ""
}

type flagValue struct {
	isBool bool
	raw    string
	record func(string)
}

func (f *flagValue) String() string { return f.raw }
func (f *flagValue) Set(s string) error {
	f.raw = s
	f.record(s)
	return nil
}
func (f *flagValue) IsBoolFlag() bool { return f.isBool }
