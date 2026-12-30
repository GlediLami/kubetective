package analyze

import (
	"fmt"
	"regexp"
)

var (
	noCommandRE = regexp.MustCompile(`exec: "([^"]+)": (?:executable file not found|stat .*no such file)|stat (\S+): no such file or directory`)
	noRightRE   = regexp.MustCompile(`exec: "([^"]+)": permission denied`)
	formatRE    = regexp.MustCompile(`exec format error`)
	mountRE     = regexp.MustCompile(`error mounting|not a directory: unknown|Are you trying to mount a directory onto a file`)
	wrongPathRE = regexp.MustCompile(`not a directory|Are you trying to mount a directory onto a file`)
	rootRE      = regexp.MustCompile(`runAsNonRoot and image`)
)

// StartProblem says why the runtime does not start a container, or "" when the
// message is not known. own is set when the image or the pod spec is the reason.
func StartProblem(msg string) (why string, own bool) {
	if g := noRightRE.FindStringSubmatch(msg); g != nil {
		return fmt.Sprintf("no permission to run %q", g[1]), true
	}
	if mountRE.MatchString(msg) {
		return "a volume cannot be mounted at the given path", wrongPathRE.MatchString(msg)
	}
	if g := noCommandRE.FindStringSubmatch(msg); g != nil {
		return fmt.Sprintf("the command %q does not exist in the image", g[1]+g[2]), g[1] != ""
	}
	if formatRE.MatchString(msg) {
		return "the image was built for another CPU architecture", true
	}
	if rootRE.MatchString(msg) {
		return "the image runs as root and runAsNonRoot forbids it", true
	}
	return "", false
}
