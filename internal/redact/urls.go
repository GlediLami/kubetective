package redact

import (
	"maps"
	"regexp"
	"slices"
	"strings"
)

// Facts keep the words of the cluster, because the rules read them. A credential is
// never one of the words that they need, so it is taken out before a fact is made.
// Then it is in no record, no answer to an agent and no report.
var (
	userInURL = regexp.MustCompile(`\b([a-zA-Z][a-zA-Z0-9+.-]*)://([^\s/@"'<>]+)@`)
	inQuery   = regexp.MustCompile(`(?i)([?&;](?:[\w.-]*(?:token|password|passwd|secret|signature|credential|api[-_]?key|access[-_]?key)|sig|pwd|auth)=)[^\s&;"'<>]+`)
	assigned  = regexp.MustCompile(`(?i)\b([\w.-]*(?:password|passwd|pwd|token|api[-_]?key|secret[-_]?key|access[-_]?key|client[-_]?secret)=)("[^"]*"|'[^']*'|[^\s&;,"'<>]+)`)
	inJSON    = regexp.MustCompile(`(?i)("[\w.-]*(?:password|passwd|pwd|token|api[-_]?key|secret[-_]?key|access[-_]?key|client[-_]?secret)"\s*:\s*)"[^"]+"`)
	header    = regexp.MustCompile(`(?i)\b((?:proxy-)?authorization["']?\s*[:=]\s*["']?(?:basic|bearer|token)\s+|bearer\s+)[A-Za-z0-9._~+/=-]{16,}`)
	knownKeys = regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{16,}|github_pat_\w{16,}|gl(?:pat|dt|rt|cbt|ptt)-[\w-]{16,}|xox[abeoprs]-[\w-]{10,}|(?:AKIA|ASIA)[0-9A-Z]{16}|sk-[\w-]{20,}|hvs\.[\w-]{16,}|AIza[\w-]{30,})`)
	jwt       = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`)
	pemKey    = regexp.MustCompile(`(?s)-----BEGIN[^-]*PRIVATE KEY-----.*?(?:-----END[^-]*PRIVATE KEY-----|$)`)
)

const hidden = "<redacted>"

// Credentials takes passwords, tokens and keys out of a text and leaves everything
// else, addresses too. Scrub is for text that other people read.
func Credentials(s string) string {
	s = pemKey.ReplaceAllString(s, hidden)
	s = userInURL.ReplaceAllStringFunc(s, func(m string) string {
		scheme, user, _ := strings.Cut(strings.TrimSuffix(m, "@"), "://")
		// ssh://git@host names only a user. In https a user alone is a token.
		if !strings.Contains(user, ":") && !strings.HasPrefix(strings.ToLower(scheme), "http") {
			return m
		}
		return scheme + "://" + hidden + "@"
	})
	s = inQuery.ReplaceAllString(s, "${1}"+hidden)
	s = header.ReplaceAllString(s, "${1}"+hidden)
	s = assigned.ReplaceAllString(s, "${1}"+hidden)
	s = inJSON.ReplaceAllString(s, `${1}"`+hidden+`"`)
	s = jwt.ReplaceAllString(s, hidden)
	return knownKeys.ReplaceAllString(s, hidden)
}

// Payload does that for each text in the payload of a fact. Lists and maps inside
// can belong to an object that others read, so they are copied and not changed.
func Payload(p map[string]any) {
	for k, v := range p {
		if clean, changed := cleaned(v); changed {
			p[k] = clean
		}
	}
}

func cleaned(v any) (any, bool) {
	switch v := v.(type) {
	case string:
		s := Credentials(v)
		return s, s != v
	case []string:
		return cleanLines(v)
	case []any:
		return cleanList(v)
	case []map[string]any:
		return cleanList(v)
	case map[string]any:
		return cleanMap(v)
	case map[string]string:
		return cleanMap(v)
	}
	return v, false
}

// cleanLines also finds a key that a log prints over several lines.
func cleanLines(lines []string) ([]string, bool) {
	out, changed := cleanList(lines)
	inKey := false
	for i, l := range lines {
		begins := strings.Contains(l, "-----BEGIN") && strings.Contains(l, "PRIVATE KEY-----")
		if inKey && !begins {
			if !changed {
				out, changed = slices.Clone(lines), true
			}
			out[i] = hidden
		}
		inKey = (inKey || begins) && !strings.Contains(l, "-----END")
	}
	return out, changed
}

func cleanList[T any](list []T) ([]T, bool) {
	var out []T
	for i, x := range list {
		if clean, changed := cleaned(any(x)); changed {
			if out == nil {
				out = append([]T{}, list...)
			}
			out[i] = clean.(T)
		}
	}
	return pick(out, list, out != nil)
}

func cleanMap[T any](m map[string]T) (map[string]T, bool) {
	var out map[string]T
	for k, x := range m {
		if clean, changed := cleaned(any(x)); changed {
			if out == nil {
				out = maps.Clone(m)
			}
			out[k] = clean.(T)
		}
	}
	return pick(out, m, out != nil)
}

func pick[T any](clean, old T, changed bool) (T, bool) {
	if changed {
		return clean, true
	}
	return old, false
}
