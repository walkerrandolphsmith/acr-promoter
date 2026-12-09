// Package promote runs one promotion: it walks the source registry, decides
// what each tag needs, optionally asks the signature gate, and copies by
// digest to the destination.
package promote

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/google/go-containerregistry/pkg/name"

	"github.com/walkerrandolphsmith/acr-promoter/internal/filter"
	"github.com/walkerrandolphsmith/acr-promoter/internal/gate"
	"github.com/walkerrandolphsmith/acr-promoter/internal/plan"
	"github.com/walkerrandolphsmith/acr-promoter/internal/registry"
)

// Log messages. They are stable so that alerts and queries can match them.
const (
	MsgCopied           = "copied"
	MsgWouldCopy        = "would copy"
	MsgSkipped          = "skipped"
	MsgRejected         = "rejected"
	MsgFailed           = "failed"
	MsgRepository       = "repository"
	MsgRepositoryFailed = "repository failed"
	MsgSummary          = "summary"
)

// Engine holds everything one run needs.
type Engine struct {
	Source      *registry.Client
	Destination *registry.Client
	// DestinationPrefix is prepended to repository names in the destination.
	DestinationPrefix string
	Repositories      *filter.Matcher
	Tags              *filter.Matcher
	Plan              plan.Options
	DryRun            bool
	Concurrency       int
	// Gate, when not nil, must approve each image before it is copied.
	Gate gate.Verifier
	// CopySignatures copies cosign signature tags and OCI referrers with
	// each approved image. It applies only when Gate is set.
	CopySignatures bool
	Log            *slog.Logger
	// LogSkipped writes a line for each skipped tag.
	LogSkipped bool
}

// Counts tallies outcomes.
type Counts struct {
	Total     int `json:"total"`
	Copied    int `json:"copied"`
	WouldCopy int `json:"wouldCopy"`
	Skipped   int `json:"skipped"`
	Rejected  int `json:"rejected"`
	Failed    int `json:"failed"`
}

func (c *Counts) add(o Counts) {
	c.Total += o.Total
	c.Copied += o.Copied
	c.WouldCopy += o.WouldCopy
	c.Skipped += o.Skipped
	c.Rejected += o.Rejected
	c.Failed += o.Failed
}

// Summary describes a finished run.
type Summary struct {
	Counts
	Repositories int
	// RepositoryErrors counts repositories that could not be processed at
	// all, for example because their tags could not be listed. Each also
	// adds one to Failed.
	RepositoryErrors int
	Duration         time.Duration
	DryRun           bool
}

// ErrSourceUnavailable wraps a failure to list the source registry, after
// which nothing could be promoted.
var ErrSourceUnavailable = errors.New("source registry unavailable")

// Run promotes everything the filters select. The error is non-nil only when
// the run could not start; per-image problems are counted in the summary.
func (e *Engine) Run(ctx context.Context) (Summary, error) {
	start := time.Now()
	sum := Summary{DryRun: e.DryRun}
	if e.Concurrency < 1 {
		e.Concurrency = 1
	}

	all, err := e.Source.Repositories(ctx)
	if err != nil {
		return sum, fmt.Errorf("%w: listing repositories in %s: %w", ErrSourceUnavailable, e.Source.Host(), err)
	}
	var repos []string
	for _, r := range all {
		if e.Repositories.Match(r) {
			repos = append(repos, r)
		}
	}
	sort.Strings(repos)
	sum.Repositories = len(repos)
	e.Log.Info("starting", "source", e.Source.Host(), "destination", e.Destination.Host(),
		"repositories", len(repos), "listed", len(all), "dryRun", e.DryRun, "force", e.Plan.Force,
		"gate", e.Gate != nil)

	var (
		mu       sync.Mutex
		wg       sync.WaitGroup
		repoSem  = make(chan struct{}, e.Concurrency)
		imageSem = make(chan struct{}, e.Concurrency)
	)
	for _, repo := range repos {
		wg.Add(1)
		repoSem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-repoSem }()
			counts, err := e.promoteRepository(ctx, repo, imageSem)
			mu.Lock()
			defer mu.Unlock()
			sum.add(counts)
			if err != nil {
				sum.Failed++
				sum.RepositoryErrors++
				e.Log.Error(MsgRepositoryFailed, "repository", repo, "error", err.Error())
				return
			}
			e.logRepository(repo, counts)
		}()
	}
	wg.Wait()
	sum.Duration = time.Since(start)
	return sum, nil
}

func (e *Engine) logRepository(repo string, c Counts) {
	attrs := []any{"repository", repo, "total", c.Total}
	if e.DryRun {
		attrs = append(attrs, "would_copy", c.WouldCopy)
	} else {
		attrs = append(attrs, "copied", c.Copied)
	}
	attrs = append(attrs, "skipped", c.Skipped)
	if e.Gate != nil {
		attrs = append(attrs, "rejected", c.Rejected)
	}
	attrs = append(attrs, "failed", c.Failed)
	e.Log.Info(MsgRepository, attrs...)
}

// LogSummary writes the run summary.
func LogSummary(log *slog.Logger, s Summary) {
	attrs := []any{"repositories", s.Repositories, "total", s.Total}
	if s.DryRun {
		attrs = append(attrs, "would_copy", s.WouldCopy)
	} else {
		attrs = append(attrs, "copied", s.Copied)
	}
	attrs = append(attrs, "skipped", s.Skipped, "rejected", s.Rejected, "failed", s.Failed,
		"repository_errors", s.RepositoryErrors, "duration", s.Duration, "dryRun", s.DryRun)
	log.Info(MsgSummary, attrs...)
}

type outcome int

const (
	outCopied outcome = iota
	outWouldCopy
	outSkipped
	outRejected
	outFailed
)

func (e *Engine) promoteRepository(ctx context.Context, repo string, imageSem chan struct{}) (Counts, error) {
	var counts Counts
	srcTags, err := e.Source.Tags(ctx, repo)
	if err != nil {
		return counts, fmt.Errorf("listing source tags: %w", err)
	}
	sort.Strings(srcTags)

	// With the gate on, cosign's attachment tags travel with the image they
	// describe; on their own they would only be rejected, being unsigned.
	attached := map[string]bool{}
	var tags []string
	for _, t := range srcTags {
		if e.Gate != nil && plan.IsAttachmentTag(t) {
			attached[t] = true
			continue
		}
		if e.Tags.Match(t) {
			tags = append(tags, t)
		}
	}
	if len(tags) == 0 {
		return counts, nil
	}

	dstRepo := e.DestinationPrefix + repo
	dstTags, err := e.Destination.Tags(ctx, dstRepo)
	if err != nil {
		return counts, fmt.Errorf("listing destination tags of %s: %w", dstRepo, err)
	}
	have := make(map[string]bool, len(dstTags))
	for _, t := range dstTags {
		have[t] = true
	}

	src, err := e.Source.Repository(repo)
	if err != nil {
		return counts, err
	}
	dst, err := e.Destination.Repository(dstRepo)
	if err != nil {
		return counts, err
	}

	var (
		mu sync.Mutex
		wg sync.WaitGroup
	)
	for _, tag := range tags {
		acquired := true
		select {
		case imageSem <- struct{}{}:
		case <-ctx.Done():
			// Still account for the tag; promoteTag fails it at once.
			acquired = false
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if acquired {
				defer func() { <-imageSem }()
			}
			out := e.promoteTag(ctx, src, dst, tag, have[tag], attached)
			mu.Lock()
			defer mu.Unlock()
			counts.Total++
			switch out {
			case outCopied:
				counts.Copied++
			case outWouldCopy:
				counts.WouldCopy++
			case outSkipped:
				counts.Skipped++
			case outRejected:
				counts.Rejected++
			case outFailed:
				counts.Failed++
			}
		}()
	}
	wg.Wait()
	return counts, nil
}

func (e *Engine) promoteTag(ctx context.Context, src, dst name.Repository, tag string, destHas bool, attached map[string]bool) outcome {
	start := time.Now()
	image := src.RepositoryStr() + ":" + tag
	log := e.Log.With("image", image)
	if dst.RepositoryStr() != src.RepositoryStr() {
		log = log.With("destination", dst.RepositoryStr()+":"+tag)
	}
	fail := func(step string, err error) outcome {
		log.Error(MsgFailed, "step", step, "error", err.Error())
		return outFailed
	}
	if err := ctx.Err(); err != nil {
		return fail("start", err)
	}

	skip := func(reason plan.Reason, attrs ...any) outcome {
		level := slog.LevelInfo
		if reason == plan.ReasonDiffers {
			// Drift between registries is worth seeing even with
			// skipped lines turned off.
			level = slog.LevelWarn
		} else if !e.LogSkipped {
			return outSkipped
		}
		log.Log(ctx, level, MsgSkipped, append([]any{"reason", string(reason)}, attrs...)...)
		return outSkipped
	}

	in := plan.Input{DestHasTag: destHas}
	if !e.Plan.NeedsSourceDigest(destHas) {
		return skip(plan.Decide(in, e.Plan).Reason)
	}
	srcDesc, err := e.Source.Head(ctx, src.Tag(tag))
	if err != nil {
		return fail("resolve source digest", err)
	}
	if srcDesc == nil {
		return skip("gone")
	}
	digest := srcDesc.Digest.String()
	log = log.With("digest", digest)
	in.SourceDigest = digest

	if e.Plan.NeedsDestDigest(destHas) {
		dd, err := e.Destination.Head(ctx, dst.Tag(tag))
		if err != nil {
			return fail("resolve destination digest", err)
		}
		if dd != nil {
			in.DestDigest = dd.Digest.String()
		}
	}

	decision := plan.Decide(in, e.Plan)
	if decision.Action == plan.Skip {
		if decision.Reason == plan.ReasonDiffers {
			return skip(decision.Reason, "destination_digest", in.DestDigest)
		}
		return skip(decision.Reason)
	}

	if e.Gate != nil {
		verdict, err := e.Gate.Verify(ctx, src.Digest(digest), e.Source.RemoteOptions(ctx))
		if err != nil {
			return fail("verify signature", err)
		}
		if !verdict.Allowed {
			log.Warn(MsgRejected, "reason", verdict.Reason)
			return outRejected
		}
	}

	if e.DryRun {
		log.Info(MsgWouldCopy, "reason", string(decision.Reason))
		return outWouldCopy
	}

	desc, err := e.Source.Get(ctx, src.Digest(digest))
	if err != nil {
		return fail("fetch manifest", err)
	}
	attrs := []any{"reason", string(decision.Reason), "media_type", string(desc.MediaType)}
	if e.Gate != nil && e.CopySignatures {
		// Write the manifest by digest, then its signatures, and only then
		// the tag. If the signatures fail, the tag is still missing and the
		// next run tries again instead of skipping an unsigned copy.
		if err := e.Destination.Push(ctx, dst.Digest(digest), desc); err != nil {
			return fail("push manifest", err)
		}
		n, err := e.copyAttachments(ctx, src, dst, digest, attached)
		if err != nil {
			return fail("copy signatures", err)
		}
		attrs = append(attrs, "signatures", n)
	}
	if err := e.Destination.Push(ctx, dst.Tag(tag), desc); err != nil {
		return fail("push", err)
	}
	log.Info(MsgCopied, append(attrs, "duration", time.Since(start))...)
	return outCopied
}

// copyAttachments copies the cosign attachment tags and OCI referrers of the
// manifest with the given digest. It returns how many it copied.
func (e *Engine) copyAttachments(ctx context.Context, src, dst name.Repository, digest string, attached map[string]bool) (int, error) {
	copied := 0
	for _, t := range plan.AttachmentTags(digest) {
		if !attached[t] {
			continue
		}
		ok, err := e.copyIfChanged(ctx, src.Tag(t), dst.Tag(t))
		if err != nil {
			return copied, fmt.Errorf("%s: %w", t, err)
		}
		if ok {
			copied++
		}
	}

	subject := src.Digest(digest)
	refs, err := e.Source.Referrers(ctx, subject)
	if err != nil {
		return copied, fmt.Errorf("listing referrers: %w", err)
	}
	for _, r := range refs {
		ok, err := e.copyIfChanged(ctx, src.Digest(r.Digest.String()), dst.Digest(r.Digest.String()))
		if err != nil {
			return copied, fmt.Errorf("referrer %s: %w", r.Digest, err)
		}
		if ok {
			copied++
		}
	}
	return copied, nil
}

// copyIfChanged copies from to to unless to already has the same digest.
func (e *Engine) copyIfChanged(ctx context.Context, from, to name.Reference) (bool, error) {
	desc, err := e.Source.Get(ctx, from)
	if err != nil {
		return false, err
	}
	existing, err := e.Destination.Head(ctx, to)
	if err != nil {
		return false, err
	}
	if existing != nil && existing.Digest == desc.Digest {
		return false, nil
	}
	return true, e.Destination.Push(ctx, to, desc)
}
