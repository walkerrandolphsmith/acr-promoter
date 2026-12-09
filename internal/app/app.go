// Package app wires configuration, authentication, the registries, the gate
// and the engine into one run, and maps the outcome to an exit code.
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"sigs.k8s.io/yaml"

	"github.com/walkerrandolphsmith/acr-promoter/internal/auth"
	"github.com/walkerrandolphsmith/acr-promoter/internal/config"
	"github.com/walkerrandolphsmith/acr-promoter/internal/filter"
	"github.com/walkerrandolphsmith/acr-promoter/internal/gate"
	"github.com/walkerrandolphsmith/acr-promoter/internal/logging"
	"github.com/walkerrandolphsmith/acr-promoter/internal/plan"
	"github.com/walkerrandolphsmith/acr-promoter/internal/promote"
	"github.com/walkerrandolphsmith/acr-promoter/internal/registry"
	"github.com/walkerrandolphsmith/acr-promoter/internal/version"
)

// Exit codes.
const (
	// ExitOK: every selected image was copied, skipped or (unless
	// gate.failOnReject is set) rejected.
	ExitOK = 0
	// ExitPartial: the run finished but at least one image or repository
	// failed, or the gate rejected an image with gate.failOnReject set.
	ExitPartial = 1
	// ExitConfig: the configuration is invalid; nothing was attempted.
	ExitConfig = 2
	// ExitFatal: the run could not start, for example because
	// authentication failed or the source catalog could not be listed.
	ExitFatal = 3
)

// Options let tests replace the outside world.
type Options struct {
	Args   []string
	Getenv func(string) string
	Stdout io.Writer
	Stderr io.Writer
	// Auth builds authenticators. Nil means the Azure factory.
	Auth auth.Factory
}

// Run executes one promotion and returns the process exit code.
func Run(ctx context.Context, o Options) int {
	cfg, res, err := config.Load(o.Args, o.Getenv, o.Stderr)
	if errors.Is(err, config.ErrHelp) {
		return ExitOK
	}
	if err != nil {
		fmt.Fprintf(o.Stderr, "configuration error: %v\n", err)
		return ExitConfig
	}
	if res.ShowVersion {
		fmt.Fprintln(o.Stdout, "acr-promoter", version.String())
		return ExitOK
	}
	if err := cfg.Validate(); err != nil {
		fmt.Fprintln(o.Stderr, "configuration error:")
		for _, line := range strings.Split(err.Error(), "\n") {
			fmt.Fprintf(o.Stderr, "  - %s\n", line)
		}
		return ExitConfig
	}
	if res.PrintConfig {
		b, err := yaml.Marshal(cfg.Redacted())
		if err != nil {
			fmt.Fprintf(o.Stderr, "printing configuration: %v\n", err)
			return ExitConfig
		}
		_, _ = o.Stdout.Write(b)
		return ExitOK
	}

	log := logging.New(o.Stdout, cfg.Log.Format, cfg.Log.Level)
	log.Info("acr-promoter", startupAttrs(cfg, res.File)...)

	if cfg.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(cfg.Timeout))
		defer cancel()
	}

	factory := o.Auth
	if factory == nil {
		factory = auth.Azure{Cloud: cfg.Azure}
	}

	// Filters were compiled once by Validate; compile again to use them.
	repos, _ := filter.New(cfg.Repositories.Include, cfg.Repositories.Exclude)
	tags, _ := filter.New(cfg.Tags.Include, cfg.Tags.Exclude)

	var verifier gate.Verifier
	if cfg.Gate.Enabled {
		v, err := gate.NewCosign(cfg.Gate)
		if err != nil {
			log.Error("gate setup failed", "error", err.Error())
			return ExitConfig
		}
		verifier = v
	}

	src, err := connect(ctx, factory, cfg.Source, cfg.Retries, "source")
	if err != nil {
		log.Error("authentication failed", "side", "source", "registry", cfg.Source.Registry, "error", err.Error())
		return ExitFatal
	}
	dst, err := connect(ctx, factory, cfg.Destination, cfg.Retries, "destination")
	if err != nil {
		log.Error("authentication failed", "side", "destination", "registry", cfg.Destination.Registry, "error", err.Error())
		return ExitFatal
	}

	eng := &promote.Engine{
		Source:            src,
		Destination:       dst,
		DestinationPrefix: cfg.Destination.RepositoryPrefix,
		Repositories:      repos,
		Tags:              tags,
		Plan:              plan.Options{Force: cfg.Force, CompareDigest: cfg.Compare == config.CompareDigest},
		DryRun:            cfg.DryRun,
		Concurrency:       cfg.Concurrency,
		Gate:              verifier,
		CopySignatures:    cfg.Gate.CopySignatures,
		Log:               log,
		LogSkipped:        cfg.Log.Skipped,
	}
	sum, err := eng.Run(ctx)
	if err != nil {
		log.Error("promotion could not start", "error", err.Error())
		return ExitFatal
	}
	promote.LogSummary(log, sum)

	switch {
	case sum.Failed > 0:
		log.Error("promotion finished with failures", "failed", sum.Failed)
		return ExitPartial
	case sum.Rejected > 0 && cfg.Gate.FailOnReject:
		log.Error("promotion finished with rejected images", "rejected", sum.Rejected)
		return ExitPartial
	}
	return ExitOK
}

// startupAttrs describes the run without secrets. Client and tenant IDs are
// identifiers, not credentials, and they are what an operator needs to check
// role assignments and federated credentials.
func startupAttrs(cfg config.Config, file string) []any {
	attrs := []any{"version", version.String()}
	if file != "" {
		attrs = append(attrs, "config", file)
	}
	for _, side := range []struct {
		name string
		r    config.Registry
	}{{"source", cfg.Source}, {"destination", cfg.Destination}} {
		attrs = append(attrs, side.name, side.r.Registry, side.name+"_auth", side.r.Auth)
		if side.r.ClientID != "" {
			attrs = append(attrs, side.name+"_client_id", side.r.ClientID)
		}
		if side.r.TenantID != "" {
			attrs = append(attrs, side.name+"_tenant_id", side.r.TenantID)
		}
	}
	return attrs
}

// connect builds the authenticator and client for one side and obtains a
// token up front, so that an identity or role problem is reported once,
// clearly, instead of as a failure on every image.
func connect(ctx context.Context, f auth.Factory, r config.Registry, retries int, side string) (*registry.Client, error) {
	a, err := f.Authenticator(ctx, r)
	if err != nil {
		return nil, err
	}
	if _, err := authn.Authorization(ctx, a); err != nil {
		return nil, err
	}
	return registry.New(registry.Options{
		Host:      r.Registry,
		Insecure:  r.Insecure,
		Auth:      a,
		Retries:   retries,
		UserAgent: "acr-promoter/" + version.Version + " (" + side + ")",
	})
}
