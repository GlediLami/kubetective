package analyze

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/GlediLami/kubetective/internal/model"
)

// SpecFault is a setting of the pod that a line of its log names as the reason: a
// config file that does not parse, or a file system that it may not write to.
type SpecFault struct {
	// Key is configfile, missingfile, readonly or denied. It is the key of the evidence too.
	Key   string
	Path  string // what the log names
	Kind  string // ConfigMap or Secret, for a file
	Name  string
	File  string // the key in it
	Claim string // a sentence that holds no text of the log
	Line  string
	// Container is the one whose log says it.
	Container string
}

// Label is the text of the evidence.
func (f SpecFault) Label() string {
	switch f.Key {
	case "configfile":
		return fmt.Sprintf("%s is key %s of %s %s", f.Path, f.File, f.Kind, f.Name)
	case "missingfile":
		return fmt.Sprintf("%s %s has no key %s", f.Kind, f.Name, f.File)
	}
	return f.Claim
}

// OfAFile reports a fault in a ConfigMap or Secret. The version of the workload has no
// part in it.
func (f SpecFault) OfAFile() bool { return f.Key == "configfile" || f.Key == "missingfile" }

var (
	unreadableRE = regexp.MustCompile(`(?i)pars(?:e|ing)|unmarshal|decod|syntax|unexpected|invalid|unknown \w+|not valid|malformed|mapping values|did not find expected|expected |duplicate|unrecogni[sz]ed|illegal|bad (?:value|format)|cannot be cast|wrong type|must be`)
	noFileRE     = regexp.MustCompile(`(?i)no such file|not found|does not exist|ENOENT|cannot find|can't open|missing`)
	readOnlyRE   = regexp.MustCompile(`(?i)read-only file system|\bEROFS\b`)
	deniedRE     = regexp.MustCompile(`(?i)permission denied|operation not permitted|\bEACCES\b|\bEPERM\b`)
	// brokenRE is the part of unreadableRE that no program uses when the file is fine, as in
	// "parsing config file" or "syntax is ok".
	brokenRE = regexp.MustCompile(`(?i)unexpected|invalid|unknown \w+|not valid|malformed|mapping values|did not find expected|duplicate|unrecogni[sz]ed|illegal|bad (?:value|format)|cannot be cast|wrong type`)
	// otherFileRE matches a reason that is not in a file, although the words are the same.
	otherFileRE = regexp.MustCompile(`(?i)unexpected status|status(?: code)?:? \d{3}|constraint|at or near|relation "|migration|licen[cs]e|in JSON at position|unexpected EOF`)
	// passedRE matches a file that the program can do without.
	passedRE  = regexp.MustCompile(`(?i)ignor|skipp|using (?:the )?defaults?|fall(?:ing|s)? ?back|optional|continuing`)
	readingRE = regexp.MustCompile(`(?i)load|read|open|pars|decod|unmarshal|process|valid`)
	placeRE   = regexp.MustCompile(`(?i)\b(?:line|column|col)\b[ :=]*\d+|:\d+:\d+\b`)
	frameRE   = regexp.MustCompile(`^\s|^Traceback|^$`)
	// farewellRE matches what a program says after the reason.
	farewellRE = regexp.MustCompile(`(?i)[,;:.]?\s*(?:exiting|shutting down|aborting|giving up|terminating|quitting)\b.*$`)
	afterRE    = regexp.MustCompile(`(?i)config|load|start|init|settings?|exit|command failed|npm ERR`)
	requestRE  = regexp.MustCompile(`\b(?:GET|HEAD|POST|PUT|PATCH|DELETE|OPTIONS) /`)
	pathRE     = regexp.MustCompile(`(?:^|[\s"'=(\[:])(/[\w.@+-]+(?:/[\w.@+-]+)*)`)
)

// maxFaultLines is how far from the end of a log the reason may stand. What comes
// after it are stack traces and farewells.
const maxFaultLines = 12

// SpecFaults finds them, one per pod.
func SpecFaults(obs []model.Observation) map[string]SpecFault {
	broken := Failing(obs)
	specs := map[string]model.Observation{}
	for _, o := range obs {
		if o.Kind == "container.spec" {
			specs[o.Resource.String()+"|"+str(o.Payload, "container")] = o
		}
	}
	version := NewVersion(obs)
	out := map[string]SpecFault{}
	for _, o := range obs {
		pod := o.Resource.String()
		if _, done := out[pod]; o.Kind != "log.snippet" || !broken[pod] || done {
			continue
		}
		name := str(o.Payload, "container")
		if f, ok := faultIn(PayloadStrings(o.Payload, "lines"), specs[pod+"|"+name], securityChange(version[pod], name)); ok {
			f.Container = name
			out[pod] = f
		}
	}
	return out
}

func faultIn(lines []string, spec model.Observation, changed string) (SpecFault, bool) {
	for i := len(lines) - 1; i >= 0 && i >= len(lines)-maxFaultLines; i-- {
		line := escapedQuoteRE.ReplaceAllString(lines[i], `"`)
		if LookupRE.MatchString(line) || unreachedRE.MatchString(line) || SaysNoError(line) {
			// The file only holds the name of what is not there.
			if errorRE.MatchString(line) {
				return SpecFault{}, false
			}
			continue
		}
		path := ""
		if m := pathRE.FindStringSubmatch(line); m != nil {
			path = strings.TrimRight(m[1], ".")
		}
		if passedRE.MatchString(line) {
			continue
		}
		switch {
		case readOnlyRE.MatchString(line):
			return readOnlyFault(spec, path, changed, line)
		case deniedRE.MatchString(line) && path != "" && !requestRE.MatchString(line) && !failsLater(lines[i+1:]) && changed != "" && !strings.Contains(changed, "readOnlyRootFilesystem"):
			return SpecFault{Key: "denied", Path: path, Line: line, Claim: "The last rollout changed the security context (" + changed + "), and the process may not use a file since then"}, true
		}
		if f, ok := fileFault(spec, line, lines, i); ok {
			f.Line = line
			return f, true
		}
	}
	return SpecFault{}, false
}

// escapedQuoteRE matches the quotes of a message inside a JSON log.
var escapedQuoteRE = regexp.MustCompile(`\\+"`)

// unreadable reports a line that says itself that a file is not valid.
func unreadable(line string) bool {
	if otherFileRE.MatchString(line) || !unreadableRE.MatchString(line) {
		return false
	}
	return errorRE.MatchString(line) || brokenRE.MatchString(line)
}

// brokenFile reports that the log calls the file in line i not valid. The message can
// stand on the next lines, but any other failure can follow too. So they count only when
// the line is an error about reading a file, or when they give a place in it.
func brokenFile(lines []string, i int) bool {
	line := lines[i]
	if unreadable(line) {
		return true
	}
	if otherFileRE.MatchString(line) {
		return false
	}
	if placeRE.MatchString(line) && strings.HasPrefix(line, " ") { // in "/etc/app/app.yaml", line 3, column 5
		for j := i - 1; j >= 0 && j >= i-3; j-- {
			if unreadable(lines[j]) {
				return true
			}
			if !frameRE.MatchString(lines[j]) {
				break
			}
		}
	}
	next := i + 1
	for next < len(lines) && frameRE.MatchString(lines[next]) && !unreadable(lines[next]) {
		next++
	}
	if next >= len(lines) || !unreadable(lines[next]) {
		return false
	}
	if errorRE.MatchString(line) && readingRE.MatchString(line) {
		return true
	}
	message := lines[next]
	for _, l := range lines[next+1:] {
		if !strings.HasPrefix(l, " ") {
			break
		}
		message += "\n" + l
	}
	return placeRE.MatchString(message)
}

// failsLater reports an error with a content of its own. Then an earlier line is not the reason.
func failsLater(lines []string) bool {
	for _, l := range lines {
		own := farewellRE.ReplaceAllString(l, "")
		if errorRE.MatchString(own) && !SaysNoError(l) && !frameRE.MatchString(l) && !afterRE.MatchString(own) && len(strings.Fields(own)) > 2 {
			return true
		}
	}
	return false
}

// fileFault matches a line with the files that come from a ConfigMap or a Secret.
func fileFault(spec model.Observation, line string, lines []string, i int) (SpecFault, bool) {
	for _, m := range PayloadMaps(spec.Payload, "config_mounts") {
		f := SpecFault{Kind: str(m, "object_kind"), Name: str(m, "object_name")}
		files := PayloadMaps(m, "files")
		for _, file := range files {
			if p := str(file, "path"); names(line, p) && brokenFile(lines, i) {
				f.Key, f.Path, f.File = "configfile", p, str(file, "key")
				f.Claim = fmt.Sprintf("It cannot read its config file %s, which is key %s of %s %s", p, f.File, f.Kind, f.Name)
				return f, true
			}
		}
		dir := strings.TrimSuffix(str(m, "path"), "/") + "/"
		at := strings.Index(line, dir)
		if at < 0 || m["single_file"] == true {
			continue
		}
		file := pathRE.FindStringSubmatch(line[at:])
		if file == nil {
			continue
		}
		key, _, nested := strings.Cut(strings.TrimRight(strings.TrimPrefix(file[1], dir), "."), "/")
		switch known := len(files) > 0; {
		case key == "" || nested:
		case known && noFileRE.MatchString(line) && !failsLater(lines[i+1:]) && !hasFile(files, dir+key):
			f.Key, f.Path, f.File = "missingfile", dir+key, key
			f.Claim = fmt.Sprintf("It needs the file %s, and %s %s has no key %s", f.Path, f.Kind, f.Name, key)
			return f, true
		case !known && unreadable(line): // a Secret is not read, so its keys are not known
			f.Key, f.Path, f.File = "configfile", dir+key, key
			f.Claim = fmt.Sprintf("It cannot read its config file %s, which is key %s of %s %s", f.Path, key, f.Kind, f.Name)
			return f, true
		}
	}
	return SpecFault{}, false
}

func hasFile(files []map[string]any, path string) bool {
	for _, f := range files {
		if str(f, "path") == path {
			return true
		}
	}
	return false
}

// names reports a path in a line, and not only the start of a longer one.
func names(line, path string) bool {
	for from := 0; path != ""; {
		i := strings.Index(line[from:], path)
		if i < 0 {
			return false
		}
		end := from + i + len(path)
		if end == len(line) || !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-/", rune(line[end])) &&
			!(line[end] == '.' && end+1 < len(line) && line[end+1] != ' ') {
			return true
		}
		from = end
	}
	return false
}

// readOnlyFault needs a setting that makes the place read-only. A volume can turn
// read-only by itself, and that is no fault of the pod.
func readOnlyFault(spec model.Observation, path, changed, line string) (SpecFault, bool) {
	under := func(dir string) bool { return path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/") }
	for _, m := range PayloadMaps(spec.Payload, "config_mounts") {
		if path != "" && under(str(m, "path")) {
			return SpecFault{Key: "readonly", Path: path, Kind: str(m, "object_kind"), Name: str(m, "object_name"), Line: line,
				Claim: fmt.Sprintf("It writes to a place that comes from %s %s, and Kubernetes mounts that read-only", str(m, "object_kind"), str(m, "object_name"))}, true
		}
	}
	for _, dir := range PayloadStrings(spec.Payload, "volume_paths") {
		if path != "" && under(dir) {
			return SpecFault{}, false
		}
	}
	// Records of older versions hold only that the security context changed.
	if spec.Payload["read_only_root"] == true || strings.Contains(changed, "readOnlyRootFilesystem") || changed == "security context" {
		return SpecFault{Key: "readonly", Path: path, Line: line, Claim: "The security context makes its root file system read-only (readOnlyRootFilesystem), and it writes to it"}, true
	}
	return SpecFault{}, false
}

// securityChange is what the rollout changed in the security context of a container.
func securityChange(r Rollout, container string) string {
	var out []string
	for _, c := range PayloadMaps(r.Observation.Payload, "changes") {
		if name := str(c, "container"); str(c, "field") != "security context" || name != "" && name != container {
			continue
		}
		setting, _, _ := strings.Cut(str(c, "from"), " ")
		if setting == "" {
			setting = "security context" // records of older versions hold no more
		}
		out = append(out, setting)
	}
	return strings.Join(out, ", ")
}
