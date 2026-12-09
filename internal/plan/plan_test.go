package plan

import "testing"

const (
	dA = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	dB = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func TestDecide(t *testing.T) {
	tests := []struct {
		name string
		in   Input
		o    Options
		want Decision
	}{
		{"new tag", Input{DestHasTag: false, SourceDigest: dA}, Options{}, Decision{Copy, ReasonNew}},
		{"new tag with force", Input{DestHasTag: false, SourceDigest: dA}, Options{Force: true}, Decision{Copy, ReasonNew}},
		{"exists, tag compare", Input{DestHasTag: true}, Options{}, Decision{Skip, ReasonExists}},
		{"same digest, digest compare", Input{true, dA, dA}, Options{CompareDigest: true}, Decision{Skip, ReasonUpToDate}},
		{"differs, digest compare", Input{true, dA, dB}, Options{CompareDigest: true}, Decision{Skip, ReasonDiffers}},
		{"differs, force", Input{true, dA, dB}, Options{Force: true}, Decision{Copy, ReasonForce}},
		{"same digest, force", Input{true, dA, dA}, Options{Force: true}, Decision{Skip, ReasonUpToDate}},
		{"differs, force and digest", Input{true, dA, dB}, Options{Force: true, CompareDigest: true}, Decision{Copy, ReasonForce}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Decide(tt.in, tt.o); got != tt.want {
				t.Errorf("Decide = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestDigestNeeds(t *testing.T) {
	tests := []struct {
		o            Options
		has          bool
		wantSrc, dst bool
	}{
		{Options{}, false, true, false},
		{Options{}, true, false, false},
		{Options{CompareDigest: true}, true, true, true},
		{Options{Force: true}, true, true, true},
		{Options{Force: true}, false, true, false},
	}
	for _, tt := range tests {
		if got := tt.o.NeedsSourceDigest(tt.has); got != tt.wantSrc {
			t.Errorf("%+v has=%v: NeedsSourceDigest = %v", tt.o, tt.has, got)
		}
		if got := tt.o.NeedsDestDigest(tt.has); got != tt.dst {
			t.Errorf("%+v has=%v: NeedsDestDigest = %v", tt.o, tt.has, got)
		}
	}
}

func TestAttachmentTags(t *testing.T) {
	hex := dA[len("sha256:"):]
	for tag, want := range map[string]bool{
		"sha256-" + hex + ".sig":  true,
		"sha256-" + hex + ".att":  true,
		"sha256-" + hex + ".sbom": true,
		"sha256-" + hex:           true,
		"sha256-" + hex + ".txt":  false,
		"sha256-abc.sig":          false,
		"1.0.0":                   false,
		"latest":                  false,
	} {
		if got := IsAttachmentTag(tag); got != want {
			t.Errorf("IsAttachmentTag(%q) = %v", tag, got)
		}
	}
	got := AttachmentTags(dA)
	if len(got) != 3 || got[0] != "sha256-"+hex+".sig" {
		t.Errorf("AttachmentTags = %v", got)
	}
	if AttachmentTags("sha512:abc") != nil {
		t.Error("AttachmentTags should ignore non-sha256 digests")
	}
}
