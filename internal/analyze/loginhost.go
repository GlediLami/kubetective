package analyze

import (
	"regexp"
	"strings"

	"github.com/GlediLami/kubetective/internal/model"
)

// A refused password names a server, or at least the kind of one. A Service of the
// cluster counts as that server only when it fits. Somebody could change a password that
// is right.

var (
	// Phrases that only one kind of server uses, or its client in front of the message.
	kindPhrases = []struct {
		kind string
		re   *regexp.Regexp
	}{
		{"postgres", regexp.MustCompile(`(?i)password authentication failed|\bpq: |\bpsql: |\bpg_\w+: |PSQLException`)},
		{"mysql", regexp.MustCompile(`(?i)access denied for user '[^']*'@`)},
		{"redis", regexp.MustCompile(`(?i)WRONGPASS|invalid username-password pair`)},
		{"amqp", regexp.MustCompile(`ACCESS_REFUSED`)},
	}
	kindNames = []struct {
		kind string
		re   *regexp.Regexp
	}{
		{"postgres", regexp.MustCompile(`(?i)postgres|pgbouncer|pgpool|timescale|cnpg|spilo|cockroach|yugabyte`)},
		{"mysql", regexp.MustCompile(`(?i)mysql|maria|percona-server|percona-xtradb|vitess|tidb`)},
		{"redis", regexp.MustCompile(`(?i)redis|valkey|keydb|dragonfly`)},
		{"mongo", regexp.MustCompile(`(?i)mongo`)},
		{"mssql", regexp.MustCompile(`(?i)mssql|sql-?server`)},
		{"amqp", regexp.MustCompile(`(?i)rabbit|amqp`)},
	}
	// notServerRE matches what stands next to a server and has its name.
	notServerRE = regexp.MustCompile(`(?i)exporter|operator|commander|admin|backup`)

	// loginNameRE matches the account and the database, which often have the name of a Service.
	loginNameRE = regexp.MustCompile("(?i)'[^']*'@'[^']*'|\\b(?:user(?:name)?|role|database|dbname|db|login|account)(?:=[\"'`]?|\\s+[\"'`])[^\\s\"'`,;)]+[\"'`]?")
	hostWordRE  = regexp.MustCompile("(?i)\\bhost(?:name|addr)?(?:=| |: ?)[\"'`]?([\\w.-]*\\w)")
	dottedRE    = regexp.MustCompile(`[a-zA-Z0-9][\w-]*(?:\.[\w-]+)+`)
	connectToRE = regexp.MustCompile("(?i)\\bconnect(?:ing|ion|ed)?(?: \\w+)? to (?:(?:the|server|database|db|host|service|broker|cache) )*[\"'`]?([\\w.-]*\\w)")
	anyServerRE = regexp.MustCompile(`(?i)^(?:the|an?|its|our|primary|main|upstream|remote|database|db|server|host|service|broker|cache|backend|store|queue|at|failed|refused)$`)
	clientSayRE = regexp.MustCompile(`(?i)\bconnect|\bpsql: |\bpg_\w+: `)
)

func kindNamed(s string) string {
	if notServerRE.MatchString(s) {
		return ""
	}
	return kindWord(s)
}

func kindWord(s string) string {
	for _, k := range kindNames {
		if k.re.MatchString(s) {
			return k.kind
		}
	}
	return ""
}

func kindOfLine(line string) string {
	for _, k := range kindPhrases {
		if k.re.MatchString(line) {
			return k.kind
		}
	}
	return kindWord(loginNameRE.ReplaceAllString(line, ""))
}

// kindOfService reads it from the image. The settings of a pod say nothing: a client of
// Redis has a REDIS_PASSWORD too.
func kindOfService(p map[string]any) string {
	if k := kindNamed(str(p, "backend_image")); k != "" {
		return k
	}
	return kindNamed(str(p, "service"))
}

// hostsIn lists what a line names as the address of a server.
func hostsIn(line string) (out []string) {
	add := func(h string) {
		if h = strings.Trim(h, "."); isHost(h) {
			out = append(out, h)
		}
	}
	for _, re := range []*regexp.Regexp{hostWordRE, portWordRE, schemeRE, hostPortRE, plainIPRE} {
		for _, m := range re.FindAllStringSubmatch(line, -1) {
			add(m[1])
		}
	}
	for _, h := range dottedRE.FindAllString(line, -1) {
		if inCluster := strings.Contains(h, ".svc") || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal"); inCluster || (Unreached{Target: h}).Outside() {
			add(h)
		}
	}
	for _, m := range connectToRE.FindAllStringSubmatch(line, -1) {
		if !anyServerRE.MatchString(m[1]) && kindNamed(m[1]) != strings.ToLower(m[1]) {
			add(m[1])
		}
	}
	return append(out, hiddenRE.FindAllString(line, -1)...)
}

// IsService reports a host that is the name of this Service, for a caller in the
// namespace from. "shop.example.com" is not the Service shop.
func IsService(host, name, ns, from string) bool {
	p := strings.Split(strings.Trim(host, "."), ".")
	if p[0] != name {
		return false
	}
	return len(p) == 1 && ns == from || len(p) > 1 && p[1] == ns && (len(p) == 2 || p[2] == "svc")
}

// saysName reports a Service that a line names in a sentence, as in "connect to db: ".
func saysName(line, name string) bool {
	return name != "" && regexp.MustCompile("(?:^|\\b(?:to|at|from|with|by|on|via) |[\"'`(@/\\[=])"+regexp.QuoteMeta(name)+"(?:[\"'`)\\],:;\\s]|$)").MatchString(line)
}

// serverOf picks the Service that refused the login, out of those that the pod calls. It
// is nil when the line names another host, or when none or several of them fit.
func serverOf(line, from string, deps []model.Observation) *model.Observation {
	kind := kindOfLine(line)
	line = loginNameRE.ReplaceAllString(line, "")
	hosts := hostsIn(line)
	var fits []*model.Observation
	for i := range deps {
		p := deps[i].Payload
		name, ns := str(p, "service"), str(p, "in_namespace")
		if ns == "" {
			ns = from
		}
		for _, h := range hosts {
			if IsService(h, name, ns, from) {
				return &deps[i]
			}
		}
		its := kindOfService(p)
		if len(hosts) > 0 || kind != "" && its != "" && its != kind {
			continue
		}
		if saysName(line, name) {
			return &deps[i]
		}
		if kind != "" && its == kind {
			fits = append(fits, &deps[i])
		}
	}
	if len(fits) == 1 {
		return fits[0]
	}
	return nil
}

// refusesUs reports a line about a login of this process. The log of a server and that of
// a website have the same words about the logins of others.
func refusesUs(line, image string, deps []model.Observation) bool {
	if !loginRefusedRE.MatchString(line) {
		return false
	}
	bare := loginNameRE.ReplaceAllString(line, "")
	named := clientSayRE.MatchString(bare) || serverOf(line, "", deps) != nil
	kind := kindOfLine(line)
	if kind != "" {
		return named || len(hostsIn(bare)) > 0 || kindNamed(image) != kind
	}
	return named && accountRE.MatchString(line)
}
