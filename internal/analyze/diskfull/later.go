package diskfull

import (
	"regexp"
	"slices"
	"strings"

	"github.com/GlediLami/kubetective/internal/analyze/logcause"
)

var (
	// writesRE are errors that follow from a full disk: something is not stored.
	writesRE = regexp.MustCompile(`(?i)\b(?:write|writing|sav(?:e|ing)|flush(?:ing)?|fsync|persist(?:ing)?|checkpoint\w*|append(?:ing)?|snapshot\w*|rdb|aof|wal|binlog)\b|\bdisk\b|read-only file system`)
	// reasonRE names a reason of its own, also in an error about a write.
	reasonRE = regexp.MustCompile(`(?i)connection|connect\b|timed? ?out|refused|broken pipe|no such host|\blookup\b|x509|certificate|unauthori[sz]ed|forbidden|denied|not permitted|\bpars(?:e|ing)\b|syntax|unexpected|invalid|corrupt|not (?:set|found|defined)|no such file`)
	// emptyRE are errors that name no reason at all.
	emptyRE = regexp.MustCompile(`(?i)(?:failed|unable|cannot|could not|error while|exception while) (?:to )?(?:start|boot|run|launch|initiali[sz]|load)(?:e|ing)?\b[^:]*$|(?:startup|start|initiali[sz]ation|command|operation|process|task|script) (?:has )?failed[.!]?$|\babort(?:ing|ed)?[.!]?$|` +
		`the database system is |\b(?:unhandled|uncaught|fatal|unexpected) (?:exception|error)(?: in thread \S+)?[.:!]?$|^\W*(?:error|fatal|panic|critical|exception)\W*$|^npm `)
)

// otherReason returns the last error after the line about space that names another
// reason, or "". An error that no rule knows counts as one: then nobody can say
// that the disk ended the program.
func otherReason(lines, paths []string) string {
	for i := len(lines) - 1; i >= 0; i-- {
		l := logcause.Later(lines[i : i+1])
		if l == "" || emptyRE.MatchString(l) {
			continue
		}
		samePath := slices.ContainsFunc(paths, func(p string) bool { return strings.Contains(l, p) })
		if reasonRE.MatchString(l) || !samePath && !writesRE.MatchString(l) {
			return l
		}
	}
	return ""
}
