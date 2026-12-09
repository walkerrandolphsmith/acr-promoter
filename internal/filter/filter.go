// Package filter selects repository and tag names with include and exclude
// patterns.
//
// A pattern is a glob unless it starts with "regex:".
//
//   - In a glob, "*" matches any run of characters except "/", "**" matches
//     any run of characters including "/", "?" matches one character other
//     than "/", and "[...]" is a character class. A glob must match the whole
//     name.
//   - After "regex:" comes a Go regular expression (RE2 syntax). It is not
//     anchored: use ^ and $ to match the whole name.
package filter

import (
	"fmt"
	"regexp"
	"strings"
)

// RegexPrefix marks a pattern as a regular expression.
const RegexPrefix = "regex:"

// Matcher decides whether a name is selected.
type Matcher struct {
	include []*regexp.Regexp
	exclude []*regexp.Regexp
}

// New compiles include and exclude patterns. An empty include list selects
// every name that no exclude pattern matches.
func New(include, exclude []string) (*Matcher, error) {
	inc, err := compileAll(include)
	if err != nil {
		return nil, fmt.Errorf("include: %w", err)
	}
	exc, err := compileAll(exclude)
	if err != nil {
		return nil, fmt.Errorf("exclude: %w", err)
	}
	return &Matcher{include: inc, exclude: exc}, nil
}

// Match reports whether name is selected.
func (m *Matcher) Match(name string) bool {
	if m == nil {
		return true
	}
	for _, re := range m.exclude {
		if re.MatchString(name) {
			return false
		}
	}
	if len(m.include) == 0 {
		return true
	}
	for _, re := range m.include {
		if re.MatchString(name) {
			return true
		}
	}
	return false
}

func compileAll(patterns []string) ([]*regexp.Regexp, error) {
	out := make([]*regexp.Regexp, 0, len(patterns))
	for _, p := range patterns {
		re, err := Compile(p)
		if err != nil {
			return nil, err
		}
		out = append(out, re)
	}
	return out, nil
}

// Compile turns one pattern into a regular expression.
func Compile(pattern string) (*regexp.Regexp, error) {
	if pattern == "" {
		return nil, fmt.Errorf("empty pattern")
	}
	if expr, ok := strings.CutPrefix(pattern, RegexPrefix); ok {
		return CompileRegexp(expr)
	}
	expr, err := globToRegexp(pattern)
	if err != nil {
		return nil, fmt.Errorf("glob %q: %w", pattern, err)
	}
	return regexp.Compile(expr)
}

// CompileRegexp compiles a regular expression with a clearer error.
func CompileRegexp(expr string) (*regexp.Regexp, error) {
	re, err := regexp.Compile(expr)
	if err != nil {
		return nil, fmt.Errorf("regular expression %q: %w", expr, err)
	}
	return re, nil
}

func globToRegexp(glob string) (string, error) {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(glob); i++ {
		c := glob[i]
		switch c {
		case '*':
			if i+1 < len(glob) && glob[i+1] == '*' {
				b.WriteString(".*")
				i++
			} else {
				b.WriteString("[^/]*")
			}
		case '?':
			b.WriteString("[^/]")
		case '[':
			end := strings.IndexByte(glob[i+1:], ']')
			if end < 0 {
				return "", fmt.Errorf("unterminated character class")
			}
			class := glob[i+1 : i+1+end]
			if class == "" {
				return "", fmt.Errorf("empty character class")
			}
			if class[0] == '!' {
				class = "^" + class[1:]
			}
			b.WriteString("[" + strings.ReplaceAll(class, `\`, `\\`) + "]")
			i += end + 1
		case '\\':
			if i+1 < len(glob) {
				i++
				b.WriteString(regexp.QuoteMeta(string(glob[i])))
			} else {
				b.WriteString(`\\`)
			}
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	return b.String(), nil
}
