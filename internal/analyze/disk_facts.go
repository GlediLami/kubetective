package analyze

import (
	"regexp"
	"strings"

	"github.com/GlediLami/kubetective/internal/model"
)

// A full disk has one message in the kernel (ENOSPC), and other things than a
// disk return the same one. So the line has to say which it is.

// Kinds of a DiskSign.
const (
	DiskFull     = "full"
	DiskQuota    = "quota"      // EDQUOT: the storage gives this user or directory no more
	DiskEtcd     = "etcd"       // the size limit of the database, whatever the disk has left
	DiskPostgres = "postgresql" // the message can come from the server, or be passed on by a client
	DiskMySQL    = "mysql"
	DiskShm      = "shm"
	DiskWatches  = "watches"
)

// DiskSign is what a log line says about space.
type DiskSign struct {
	Kind string
	// Paths are the absolute paths in the line.
	Paths []string
}

var (
	noSpaceRE = regexp.MustCompile(`(?i)no space left on device|\bENOSPC\b|there is not enough space on the disk`)
	quotaRE   = regexp.MustCompile(`(?i)disk quota exceeded|\bEDQUOT\b`)
	etcdRE    = regexp.MustCompile(`(?i)mvcc: database space exceeded|alarm:NOSPACE|\bNOSPACE alarm\b`)
	postgreRE = regexp.MustCompile(`(?i)could not (?:extend|write(?: to)?|create) (?:temporary )?(?:file|block)\b.*(?:no space left|disk quota|wrote only)|could not extend file "[^"]+": wrote only|\bDiskFull\b`)
	mysqlRE   = regexp.MustCompile(`(?i)disk is full writing|(?:os errno|errcode:?|error number|errno:) 28\b`)
	shmRE     = regexp.MustCompile(`(?i)shared memory segment|/dev/shm\b`)
	watchesRE = regexp.MustCompile(`(?i)inotify|fsnotify|file ?watch|\bwatch(?:er|ers|es)?\b`)
	// otherRE are kernel tables that answer with ENOSPC too. No disk is full then,
	// and the line does not say enough to name a cause.
	otherRE      = regexp.MustCompile(`(?i)semaphore|semget|netlink|\be?bpf|\bmap\b|cgroup|/sys/|/proc/|ipset|iptables|nf_tables|nftables|conntrack|\bVF\b`)
	diskPathRE   = regexp.MustCompile(`(?:^|[\s"'=:(\[,` + "`" + `])(/[A-Za-z0-9._@%+~][A-Za-z0-9._@%+~/-]*)`)
	diskSourceRE = regexp.MustCompile(`\.(?:m?js|cjs|ts|go|py|rb|java|php|rs|c|cc|cpp)$`)
)

// DiskLine reads a log line about a disk that is full, or that only looks so.
func DiskLine(line string) (DiskSign, bool) {
	space := noSpaceRE.MatchString(line)
	s := DiskSign{}
	switch {
	case etcdRE.MatchString(line):
		return DiskSign{Kind: DiskEtcd}, true
	case space && watchesRE.MatchString(line):
		return DiskSign{Kind: DiskWatches}, true
	case space && shmRE.MatchString(line):
		s.Kind = DiskShm
	case space && otherRE.MatchString(line):
		return s, false
	case postgreRE.MatchString(line):
		s.Kind = DiskPostgres
	case mysqlRE.MatchString(line):
		s.Kind = DiskMySQL
	case quotaRE.MatchString(line):
		s.Kind = DiskQuota
	case space:
		s.Kind = DiskFull
	default:
		return s, false
	}
	for _, m := range diskPathRE.FindAllStringSubmatch(line, -1) {
		if p := strings.TrimRight(m[1], ".:/"); p != "" && !diskSourceRE.MatchString(p) {
			s.Paths = append(s.Paths, p)
		}
	}
	return s, true
}

// SaysDiskFull reports a log with such a line.
func SaysDiskFull(o model.Observation) bool {
	if o.Kind != "log.snippet" {
		return false
	}
	_, i := LastDiskLine(PayloadStrings(o.Payload, "lines"))
	return i >= 0
}

// KubeletDiskFull reports an event in which the kubelet or the container runtime
// finds no space on the node while it starts the pod.
func KubeletDiskFull(o model.Observation) bool {
	if o.Kind != "event.recorded" {
		return false
	}
	switch str(o.Payload, "reason") {
	case "FailedCreatePodSandBox", "Failed", "ErrImagePull", "FailedCreatePodContainer":
		msg := str(o.Payload, "message")
		return noSpaceRE.MatchString(msg) && !otherRE.MatchString(msg) && !watchesRE.MatchString(msg)
	}
	return false
}

// LastDiskLine returns the last line about space and where it is, or -1.
func LastDiskLine(lines []string) (DiskSign, int) {
	for i := len(lines) - 1; i >= 0; i-- {
		if s, ok := DiskLine(lines[i]); ok {
			return s, i
		}
	}
	return DiskSign{}, -1
}

// MountAbove returns the mount path that holds every one of the paths, or "" when
// they are on no mount. ok is false without a path, or when they are at different
// places, as in a copy.
func MountAbove(mounts, paths []string) (at string, ok bool) {
	for i, p := range paths {
		best := ""
		for _, m := range mounts {
			dir := strings.TrimRight(m, "/")
			if (p == dir || strings.HasPrefix(p, dir+"/")) && len(m) > len(best) {
				best = m
			}
		}
		if i > 0 && best != at {
			return "", false
		}
		at = best
	}
	return at, len(paths) > 0
}
