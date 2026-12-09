package gate

import (
	"encoding/base64"
	"encoding/json"
	"testing"
)

func statement(t *testing.T, predicateType string, predicate any) Statement {
	t.Helper()
	b, err := json.Marshal(predicate)
	if err != nil {
		t.Fatal(err)
	}
	return Statement{PredicateType: predicateType, Predicate: b}
}

func githubV1(repo, ref string) map[string]any {
	return map[string]any{
		"buildDefinition": map[string]any{
			"externalParameters": map[string]any{
				"workflow": map[string]any{"repository": repo, "ref": ref, "path": ".github/workflows/release.yml"},
			},
		},
	}
}

func TestSources(t *testing.T) {
	v1 := statement(t, SLSAProvenanceV1, map[string]any{
		"buildDefinition": map[string]any{
			"externalParameters": map[string]any{"source": "git+https://gitlab.example.com/contoso/app@refs/tags/v1.2.3"},
			"resolvedDependencies": []map[string]any{
				{"uri": "git+https://github.com/contoso/lib@refs/heads/main"},
				{"uri": "pkg:docker/alpine@3.20"},
			},
		},
	})
	got := v1.Sources()
	if len(got) != 2 || got[0].Ref != "refs/tags/v1.2.3" || got[1].Repository != "https://github.com/contoso/lib" {
		t.Errorf("v1 sources = %+v", got)
	}

	v02 := statement(t, SLSAProvenanceV02, map[string]any{
		"invocation": map[string]any{"configSource": map[string]any{"uri": "git+https://github.com/contoso/app@refs/heads/main"}},
		"materials":  []map[string]any{{"uri": "git+ssh://git@github.com/contoso/app"}},
	})
	got = v02.Sources()
	if len(got) != 2 || got[0] != (Source{"https://github.com/contoso/app", "refs/heads/main"}) ||
		got[1] != (Source{Repository: "ssh://git@github.com/contoso/app"}) {
		t.Errorf("v0.2 sources = %+v", got)
	}

	if s := statement(t, "https://spdx.dev/Document", map[string]any{}).Sources(); s != nil {
		t.Errorf("non-provenance sources = %+v", s)
	}
}

func TestParseGitURI(t *testing.T) {
	tests := map[string]Source{
		"git+https://github.com/contoso/app@refs/heads/main": {"https://github.com/contoso/app", "refs/heads/main"},
		"git+https://github.com/contoso/app@0123abcd":        {"https://github.com/contoso/app", "0123abcd"},
		"git+ssh://git@github.com/contoso/app":               {Repository: "ssh://git@github.com/contoso/app"},
		"git+ssh://git@github.com/contoso/app@refs/tags/v1":  {"ssh://git@github.com/contoso/app", "refs/tags/v1"},
	}
	for in, want := range tests {
		got, ok := parseGitURI(in)
		if !ok || got != want {
			t.Errorf("parseGitURI(%q) = %+v, %v; want %+v", in, got, ok, want)
		}
	}
	if _, ok := parseGitURI("https://github.com/contoso/app"); ok {
		t.Error("a URI without git+ should not parse")
	}
}

func TestRequirement(t *testing.T) {
	main := statement(t, SLSAProvenanceV1, githubV1("https://github.com/contoso/app", "refs/heads/main"))
	feature := statement(t, SLSAProvenanceV1, githubV1("https://github.com/contoso/app", "refs/heads/feature"))
	sbom := statement(t, "https://spdx.dev/Document", map[string]any{})

	tests := []struct {
		name string
		r    Requirement
		st   Statement
		want bool
	}{
		{"any provenance", Requirement{}, feature, true},
		{"not provenance", Requirement{}, sbom, false},
		{"exact ref", Requirement{SourceRef: "refs/heads/main"}, main, true},
		{"short ref", Requirement{SourceRef: "main"}, main, true},
		{"wrong ref", Requirement{SourceRef: "refs/heads/main"}, feature, false},
		{"repo normalized", Requirement{SourceRepository: "HTTPS://github.com/contoso/app.git/"}, main, true},
		{"repo and ref", Requirement{SourceRef: "main", SourceRepository: "https://github.com/contoso/app"}, main, true},
		{"wrong repo", Requirement{SourceRef: "main", SourceRepository: "https://github.com/contoso/other"}, main, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.r.Satisfied(tt.st); got != tt.want {
				t.Errorf("Satisfied = %v, want %v", got, tt.want)
			}
		})
	}
	if s := (Requirement{SourceRef: "main", SourceRepository: "r"}).String(); s != "repository r and ref main" {
		t.Errorf("String = %q", s)
	}
}

func TestParseEnvelope(t *testing.T) {
	inner := `{"predicateType":"https://slsa.dev/provenance/v1","predicate":{"a":1}}`
	env, _ := json.Marshal(map[string]string{
		"payloadType": "application/vnd.in-toto+json",
		"payload":     base64.StdEncoding.EncodeToString([]byte(inner)),
	})
	st, err := ParseEnvelope(env)
	if err != nil || st.PredicateType != SLSAProvenanceV1 {
		t.Fatalf("ParseEnvelope = %+v, %v", st, err)
	}
	if _, err := ParseEnvelope([]byte(`{"payload":"!!"}`)); err == nil {
		t.Error("expected an error for a bad payload")
	}
}
