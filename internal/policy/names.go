package policy

import (
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"

	"github.com/cruxstack/github-ops-app/internal/domain"
)

// minPrefix is the shortest name that matches a longer one it starts, so
// "Chris" matches "Christopher" but "Al" does not match "Alexander".
const minPrefix = 3

// particles are the parts of family names, such as "de" in "de la Cruz",
// that don't identify a family on their own.
var particles = map[string]bool{
	"al": true, "bin": true, "binti": true, "da": true, "das": true,
	"de": true, "del": true, "della": true, "den": true, "der": true,
	"di": true, "do": true, "dos": true, "du": true, "el": true,
	"la": true, "le": true, "st": true, "ten": true, "ter": true,
	"van": true, "von": true, "y": true,
}

// checkName returns how a GitHub profile name fails a name requirement,
// and false, or true if it meets it. The comparison with Okta is lenient:
// it ignores case, accents, punctuation, word order, and extra words, a
// family name matches on any of its words, and a first name matches the
// Okta first name or nickname, or a name either one starts.
func checkName(requirement, name string, profile domain.UserProfile) (domain.PolicyViolation, bool) {
	violation := func(problem, expected string) (domain.PolicyViolation, bool) {
		return domain.PolicyViolation{
			Kind:        domain.ViolationName,
			NameProblem: problem,
			Name:        strings.TrimSpace(name),
			Expected:    expected,
		}, false
	}

	words := nameWords(name)
	switch {
	case len(words) == 0:
		return violation(domain.NameMissing, "")
	case len(words) < 2:
		return violation(domain.NameIncomplete, "")
	case requirement == domain.NamePresent:
		return domain.PolicyViolation{}, true
	}

	if last := nameWords(profile.LastName); len(last) > 0 && !hasFamilyName(words, last) {
		return violation(domain.NameNoLastName, profile.LastName)
	}
	if requirement == domain.NameFullName && profile.FirstName != "" && !hasFirstName(words, profile) {
		return violation(domain.NameNoFirstName, profile.FirstName)
	}
	return domain.PolicyViolation{}, true
}

// nameWords splits a name into lowercase words without accents or
// punctuation, so "José O'Brien-Smith" is [jose obrien smith].
func nameWords(s string) []string {
	fold := transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC)
	if folded, _, err := transform.String(fold, s); err == nil {
		s = folded
	}
	s = strings.Map(func(r rune) rune {
		switch r {
		case '\'', '’', '`':
			return -1
		}
		return unicode.ToLower(r)
	}, s)
	return strings.FieldsFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// hasFamilyName returns true if words include the family name, in full or
// by any word of it other than a particle.
func hasFamilyName(words, family []string) bool {
	for i := 0; i+len(family) <= len(words); i++ {
		if slices.Equal(words[i:i+len(family)], family) {
			return true
		}
	}
	for _, part := range family {
		if (len(family) == 1 || !particles[part]) && slices.Contains(words, part) {
			return true
		}
	}
	return false
}

// hasFirstName returns true if words include the Okta first name or
// nickname, or a name one of them starts or that starts one of them.
func hasFirstName(words []string, profile domain.UserProfile) bool {
	candidates := append(nameWords(profile.FirstName), nameWords(profile.NickName)...)
	for _, word := range words {
		for _, c := range candidates {
			if word == c || isPrefixName(word, c) || isPrefixName(c, word) {
				return true
			}
		}
	}
	return false
}

// isPrefixName returns true if short is long's start and long enough to
// count.
func isPrefixName(short, long string) bool {
	return len([]rune(short)) >= minPrefix && strings.HasPrefix(long, short)
}
