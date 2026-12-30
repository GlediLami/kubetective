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
	url       = regexp.MustCompile(`\b([a-zA-Z][a-zA-Z0-9+.-]*)://([^\s"'<>]+)`)
	port      = regexp.MustCompile(`^(?:\d*$|\d+[,.;:)\]}])`)
	mysqlUser = regexp.MustCompile(`\b([\w.-]+):[^\s/][^\s]*@(tcp|unix)\(`)
	flag      = regexp.MustCompile(`(?i)(--?(?:[\w-]+-)?(?:password|passwd|token|secret|api-?key)\s+)([^\s-]\S{5,})`)
	named     = regexp.MustCompile(`(?i)\b((?:password|passwd)["']?:\s*)([^\s/"',;]{6,})`)
	inQuery   = regexp.MustCompile(`(?i)([?&;](?:[\w.-]*(?:token|password|passwd|secret|signature|credential|api[-_]?key|access[-_]?key)|sig|pwd|auth)=)[^\s&;"'<>]+`)
	assigned  = regexp.MustCompile(`(?i)\b([\w.-]*(?:password|passwd|pwd|token|api[-_]?key|secret[-_]?key|access[-_]?key|account[-_]?key|client[-_]?secret)=)("[^"]*"|'[^']*'|[^\s&;,"'<>]+)`)
	inJSON    = regexp.MustCompile(`(?i)("[\w.-]*(?:password|passwd|pwd|token|api[-_]?key|secret[-_]?key|access[-_]?key|client[-_]?secret)"\s*:\s*)"[^"]+"`)
	header    = regexp.MustCompile(`(?i)\b((?:proxy-)?authorization["']?\s*[:=]\s*["']?(?:basic|bearer|token)\s+)[A-Za-z0-9._~+/=-]{4,}|(\bbearer\s+)[A-Za-z0-9._~+/=-]{16,}|\b((?:x-api-key|x-auth-token|x-vault-token|private-token)["']?\s*[:=]\s*["']?)[^\s"',;]+`)
	knownKeys = regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{16,}|github_pat_\w{16,}|gl(?:pat|dt|rt|cbt|ptt)-[\w-]{16,}|xox[abeoprs]-[\w-]{10,}|(?:AKIA|ASIA)[0-9A-Z]{16}|sk-[\w-]{20,}|[sr]k_(?:live|test)_\w{16,}|dckr_pat_[\w-]{16,}|npm_\w{30,}|hf_\w{30,}|hvs\.[\w-]{16,}|AIza[\w-]{30,})`)
	jwt       = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`)
	pemKey    = regexp.MustCompile(`(?s)-----BEGIN[^-]*PRIVATE KEY-----.*?(?:-----END[^-]*PRIVATE KEY-----|$)`)
)

const hidden = "<redacted>"

// Credentials takes passwords, tokens and keys out of a text and leaves everything
// else, addresses too. Scrub is for text that other people read.
func Credentials(s string) string {
	s = pemKey.ReplaceAllString(s, hidden)
	s = replace(url, s, func(m []string, end bool) string { return m[1] + "://" + withoutUser(m[1], m[2], end) })
	s = mysqlUser.ReplaceAllString(s, "${1}:"+hidden+"@${2}(")
	for _, re := range []*regexp.Regexp{flag, named} {
		s = replace(re, s, func(m []string, _ bool) string {
			if !strings.ContainsAny(m[2], "0123456789") {
				return m[0] // a word of a sentence, such as "--token required"
			}
			return m[1] + hidden
		})
	}
	s = inQuery.ReplaceAllString(s, "${1}"+hidden)
	s = header.ReplaceAllString(s, "${1}${2}${3}"+hidden)
	s = assigned.ReplaceAllString(s, "${1}"+hidden)
	s = inJSON.ReplaceAllString(s, `${1}"`+hidden+`"`)
	s = jwt.ReplaceAllString(s, hidden)
	return knownKeys.ReplaceAllString(s, hidden)
}

// withoutUser takes the user and the password out of what follows "://". A password
// can hold "/" and "@", although it should not. When the text ends inside of it,
// because somebody cut the message, there is no "@" at all.
func withoutUser(scheme, rest string, end bool) string {
	host := rest
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		host = rest[:i]
	}
	at := strings.LastIndex(host, "@")
	name, after, colon := strings.Cut(host, ":")
	if at < 0 && colon && !strings.HasPrefix(name, "[") && !port.MatchString(after) {
		if at = strings.LastIndex(rest, "@"); at < 0 && end {
			return hidden
		}
	}
	// ssh://git@host names only a user. In https a user alone is a token.
	if at < 0 || !strings.Contains(rest[:at], ":") && !strings.HasPrefix(strings.ToLower(scheme), "http") {
		return rest
	}
	return hidden + rest[at:]
}

// replace is ReplaceAllStringFunc with the groups of the match, and says whether the
// text ends with it.
func replace(re *regexp.Regexp, s string, with func(groups []string, end bool) string) string {
	var b strings.Builder
	last := 0
	for _, at := range re.FindAllStringSubmatchIndex(s, -1) {
		groups := make([]string, len(at)/2)
		for i := range groups {
			if at[2*i] >= 0 {
				groups[i] = s[at[2*i]:at[2*i+1]]
			}
		}
		b.WriteString(s[last:at[0]] + with(groups, at[1] == len(s)))
		last = at[1]
	}
	return b.String() + s[last:]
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
