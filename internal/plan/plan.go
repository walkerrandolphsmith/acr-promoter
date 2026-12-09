// Package plan decides, for one source tag, whether the promoter copies it or
// leaves the destination alone. It holds no I/O so that every rule can be
// tested directly.
package plan

import "regexp"

// Action is what happens to a tag.
type Action int

const (
	// Copy copies the source manifest to the destination tag.
	Copy Action = iota
	// Skip leaves the destination as it is.
	Skip
)

func (a Action) String() string {
	if a == Copy {
		return "copy"
	}
	return "skip"
}

// Reason explains a decision. It appears in the log.
type Reason string

const (
	// ReasonNew means the destination has no such tag.
	ReasonNew Reason = "new"
	// ReasonExists means the destination has the tag and compare is "tag".
	ReasonExists Reason = "exists"
	// ReasonUpToDate means the destination tag points at the source digest.
	ReasonUpToDate Reason = "up-to-date"
	// ReasonDiffers means the destination tag points at another digest and force is off.
	ReasonDiffers Reason = "differs"
	// ReasonForce means the destination tag points at another digest and force is on.
	ReasonForce Reason = "force"
)

// Options are the settings that affect a decision.
type Options struct {
	// Force overwrites a destination tag that points at another digest.
	Force bool
	// CompareDigest compares digests; otherwise an existing tag counts as up to date.
	CompareDigest bool
}

// NeedsSourceDigest reports whether the decision for a tag needs the source
// digest. When it returns false the decision can be made from the tag lists
// alone, which saves one request per tag.
func (o Options) NeedsSourceDigest(destHasTag bool) bool {
	return !destHasTag || o.Force || o.CompareDigest
}

// NeedsDestDigest reports whether the decision needs the destination digest.
func (o Options) NeedsDestDigest(destHasTag bool) bool {
	return destHasTag && (o.Force || o.CompareDigest)
}

// Input describes one tag. Digests are empty when they were not needed.
type Input struct {
	DestHasTag   bool
	SourceDigest string
	DestDigest   string
}

// Decision is the outcome for one tag.
type Decision struct {
	Action Action
	Reason Reason
}

// Decide applies the rules:
//
//   - a tag missing from the destination is copied;
//   - a tag whose destination digest equals the source digest is skipped,
//     even with force, because there is nothing to change;
//   - with force, a tag whose destination digest differs is copied;
//   - with compare "digest", a differing tag is skipped and reported;
//   - with compare "tag", an existing tag is skipped.
func Decide(in Input, o Options) Decision {
	switch {
	case !in.DestHasTag:
		return Decision{Copy, ReasonNew}
	case in.SourceDigest != "" && in.SourceDigest == in.DestDigest:
		return Decision{Skip, ReasonUpToDate}
	case o.Force:
		return Decision{Copy, ReasonForce}
	case o.CompareDigest:
		return Decision{Skip, ReasonDiffers}
	default:
		return Decision{Skip, ReasonExists}
	}
}

// cosignTag matches the tags cosign uses to attach signatures, attestations
// and SBOMs to an image (sha256-<hex>.sig and so on), and the referrers tag
// schema's fallback tags (sha256-<hex>).
var cosignTag = regexp.MustCompile(`^sha256-[0-9a-f]{64}(\.(sig|att|sbom))?$`)

// IsAttachmentTag reports whether tag holds signatures or other artifacts that
// describe another manifest rather than an image of its own.
func IsAttachmentTag(tag string) bool {
	return cosignTag.MatchString(tag)
}

// AttachmentTags returns the tags that may hold artifacts attached to the
// manifest with the given digest ("sha256:<hex>").
func AttachmentTags(digest string) []string {
	const prefix = "sha256:"
	if len(digest) != len(prefix)+64 || digest[:len(prefix)] != prefix {
		return nil
	}
	base := "sha256-" + digest[len(prefix):]
	return []string{base + ".sig", base + ".att", base + ".sbom"}
}
