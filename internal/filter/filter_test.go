package filter

import "testing"

func TestMatch(t *testing.T) {
	tests := []struct {
		name             string
		include, exclude []string
		in               string
		want             bool
	}{
		{"empty selects all", nil, nil, "team/app", true},
		{"star stays in segment", []string{"team/*"}, nil, "team/app", true},
		{"star does not cross slash", []string{"team/*"}, nil, "team/sub/app", false},
		{"double star crosses slash", []string{"team/**"}, nil, "team/sub/app", true},
		{"double star suffix", []string{"acr/tasks**"}, nil, "acr/tasks", true},
		{"glob is anchored", []string{"app"}, nil, "my-app", false},
		{"question mark", []string{"v?"}, nil, "v1", true},
		{"question mark not slash", []string{"a?b"}, nil, "a/b", false},
		{"character class", []string{"v[0-9].*"}, nil, "v1.2", true},
		{"negated class", []string{"v[!0-9]*"}, nil, "v1", false},
		{"dot is literal", []string{"1.0"}, nil, "1x0", false},
		{"escaped star", []string{`a\*`}, nil, "a*", true},
		{"regex unanchored", []string{"regex:rc"}, nil, "1.0-rc1", true},
		{"regex anchored", []string{`regex:^v\d+\.\d+\.\d+$`}, nil, "v1.2.3", true},
		{"regex anchored rejects", []string{`regex:^v\d+\.\d+\.\d+$`}, nil, "v1.2.3-rc1", false},
		{"exclude wins", []string{"**"}, []string{"*-rc*"}, "1.0-rc1", false},
		{"exclude only", nil, []string{"acr/tasks**"}, "acr/tasks/logs", false},
		{"exclude only passes others", nil, []string{"acr/tasks**"}, "team/app", true},
		{"any include matches", []string{"a", "b"}, nil, "b", true},
		{"no include matches", []string{"a", "b"}, nil, "c", false},
		{"cosign tag excluded by regex", nil, []string{`regex:^sha256-[0-9a-f]{64}\.(sig|att|sbom)$`}, "sha256-" + hex64 + ".sig", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, err := New(tt.include, tt.exclude)
			if err != nil {
				t.Fatal(err)
			}
			if got := m.Match(tt.in); got != tt.want {
				t.Errorf("Match(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

const hex64 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestNilMatcherSelectsAll(t *testing.T) {
	var m *Matcher
	if !m.Match("anything") {
		t.Fatal("nil matcher should select everything")
	}
}

func TestCompileErrors(t *testing.T) {
	for _, p := range []string{"", "regex:(", "v[0-9", "v[]"} {
		if _, err := Compile(p); err == nil {
			t.Errorf("Compile(%q) succeeded, want error", p)
		}
	}
	if _, err := New([]string{"ok"}, []string{"regex:["}); err == nil {
		t.Error("New with a bad exclude pattern succeeded")
	}
}
