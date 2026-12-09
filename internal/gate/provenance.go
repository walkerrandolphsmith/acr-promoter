package gate

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
)

// SLSA provenance predicate types the gate understands.
const (
	SLSAProvenanceV1  = "https://slsa.dev/provenance/v1"
	SLSAProvenanceV02 = "https://slsa.dev/provenance/v0.2"
)

// Statement is the part of an in-toto statement the gate reads.
type Statement struct {
	PredicateType string          `json:"predicateType"`
	Predicate     json.RawMessage `json:"predicate"`
}

// ParseEnvelope decodes a DSSE envelope and the in-toto statement inside it.
// The signature has already been verified by the time this is called.
func ParseEnvelope(envelope []byte) (Statement, error) {
	var env struct {
		PayloadType string `json:"payloadType"`
		Payload     string `json:"payload"`
	}
	if err := json.Unmarshal(envelope, &env); err != nil {
		return Statement{}, fmt.Errorf("decoding DSSE envelope: %w", err)
	}
	raw, err := base64.StdEncoding.DecodeString(env.Payload)
	if err != nil {
		if raw, err = base64.RawURLEncoding.DecodeString(env.Payload); err != nil {
			return Statement{}, fmt.Errorf("decoding DSSE payload: %w", err)
		}
	}
	var st Statement
	if err := json.Unmarshal(raw, &st); err != nil {
		return Statement{}, fmt.Errorf("decoding in-toto statement: %w", err)
	}
	return st, nil
}

// IsProvenance reports whether the statement carries SLSA provenance.
func (s Statement) IsProvenance() bool {
	return s.PredicateType == SLSAProvenanceV1 || s.PredicateType == SLSAProvenanceV02
}

// Source is a repository and ref recorded by a provenance predicate.
type Source struct {
	Repository string
	Ref        string
}

// Sources extracts the source repositories and refs a provenance predicate
// records. It reads the fields that common builders fill in:
//
//   - SLSA v1: buildDefinition.externalParameters.workflow.{repository,ref}
//     (GitHub Actions), and git+<repo>@<ref> URIs in externalParameters and
//     buildDefinition.resolvedDependencies.
//   - SLSA v0.2: invocation.configSource.uri and materials[].uri, both as
//     git+<repo>@<ref> URIs.
func (s Statement) Sources() []Source {
	var out []Source
	switch s.PredicateType {
	case SLSAProvenanceV1:
		var p struct {
			BuildDefinition struct {
				ExternalParameters   map[string]any `json:"externalParameters"`
				ResolvedDependencies []struct {
					URI string `json:"uri"`
				} `json:"resolvedDependencies"`
			} `json:"buildDefinition"`
		}
		if json.Unmarshal(s.Predicate, &p) != nil {
			return nil
		}
		ext := p.BuildDefinition.ExternalParameters
		if wf, ok := ext["workflow"].(map[string]any); ok {
			repo, _ := wf["repository"].(string)
			ref, _ := wf["ref"].(string)
			if repo != "" || ref != "" {
				out = append(out, Source{Repository: repo, Ref: ref})
			}
		}
		for _, v := range ext {
			if str, ok := v.(string); ok {
				if src, ok := parseGitURI(str); ok {
					out = append(out, src)
				}
			}
		}
		for _, d := range p.BuildDefinition.ResolvedDependencies {
			if src, ok := parseGitURI(d.URI); ok {
				out = append(out, src)
			}
		}
	case SLSAProvenanceV02:
		var p struct {
			Invocation struct {
				ConfigSource struct {
					URI string `json:"uri"`
				} `json:"configSource"`
			} `json:"invocation"`
			Materials []struct {
				URI string `json:"uri"`
			} `json:"materials"`
		}
		if json.Unmarshal(s.Predicate, &p) != nil {
			return nil
		}
		if src, ok := parseGitURI(p.Invocation.ConfigSource.URI); ok {
			out = append(out, src)
		}
		for _, m := range p.Materials {
			if src, ok := parseGitURI(m.URI); ok {
				out = append(out, src)
			}
		}
	}
	return out
}

// parseGitURI splits "git+https://github.com/contoso/app@refs/heads/main".
func parseGitURI(uri string) (Source, bool) {
	rest, ok := strings.CutPrefix(uri, "git+")
	if !ok {
		return Source{}, false
	}
	// The ref follows the last "@", but an "@" can also introduce the user
	// in ssh URIs (git+ssh://git@host/repo). Treat the suffix as a ref only
	// when it looks like one: a full refs/... name or a single path segment
	// such as a commit SHA.
	if at := strings.LastIndex(rest, "@"); at >= 0 {
		ref := rest[at+1:]
		if strings.HasPrefix(ref, "refs/") || (ref != "" && !strings.Contains(ref, "/")) {
			return Source{Repository: rest[:at], Ref: ref}, true
		}
	}
	return Source{Repository: rest}, true
}

// Requirement is what a provenance statement must record.
type Requirement struct {
	// SourceRef, when set, must equal the recorded ref. A short name such as
	// "main" or "v1.2.3" also matches refs/heads/<name> and refs/tags/<name>.
	SourceRef string
	// SourceRepository, when set, must equal the recorded repository,
	// ignoring case, a trailing slash, a trailing ".git" and a "git+" prefix.
	SourceRepository string
}

// Satisfied reports whether the statement is SLSA provenance that records a
// source matching the requirement.
func (r Requirement) Satisfied(s Statement) bool {
	if !s.IsProvenance() {
		return false
	}
	if r.SourceRef == "" && r.SourceRepository == "" {
		return true
	}
	for _, src := range s.Sources() {
		if r.SourceRef != "" && !refMatches(r.SourceRef, src.Ref) {
			continue
		}
		if r.SourceRepository != "" && normalizeRepo(r.SourceRepository) != normalizeRepo(src.Repository) {
			continue
		}
		return true
	}
	return false
}

// String describes the requirement for log lines.
func (r Requirement) String() string {
	var parts []string
	if r.SourceRepository != "" {
		parts = append(parts, "repository "+r.SourceRepository)
	}
	if r.SourceRef != "" {
		parts = append(parts, "ref "+r.SourceRef)
	}
	if len(parts) == 0 {
		return "any source"
	}
	return strings.Join(parts, " and ")
}

func refMatches(want, got string) bool {
	if got == "" {
		return false
	}
	if want == got {
		return true
	}
	if !strings.HasPrefix(want, "refs/") {
		return got == "refs/heads/"+want || got == "refs/tags/"+want
	}
	return false
}

func normalizeRepo(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimPrefix(s, "git+")
	s = strings.TrimSuffix(s, "/")
	s = strings.TrimSuffix(s, ".git")
	return s
}
