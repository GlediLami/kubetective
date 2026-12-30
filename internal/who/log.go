package who

import (
	"regexp"
	"strings"

	"github.com/GlediLami/kubetective/internal/analyze"
	"github.com/GlediLami/kubetective/internal/model"
)

// A process can fail for a thousand reasons outside of it, and no list holds them
// all. So a log line counts against the workload only when ownRE knows it: it names
// the program, its settings or its files. Every other line leaves the answer open.

// setting is a word for something that the owner sets.
const setting = `(?:env(?:ironment)?(?: var(?:iable)?s?)?|variables?|settings?|options?|flags?|arguments?|parameters?|propert(?:y|ies)|directives?|config(?:uration)?(?: (?:key|value|option|field|entry)s?)?)`

// lacks is what a program says about a setting that it needs.
const lacks = `(?:is |are |was |were )?(?:not (?:set|defined|specified|provided|configured)|unset|undefined|required|missing|empty|mandatory)`

var ownRE = regexp.MustCompile(`(?i)` + strings.Join([]string{
	// A mistake in the program.
	`runtime error: |nil pointer|nil map|index out of (?:range|bounds)|segmentation fault|SIGSEGV|stack overflow|StackOverflowError|all goroutines are asleep|concurrent map|double free|division by zero`,
	`\b(?:SyntaxError|IndentationError|NameError|TypeError|AttributeError|ImportError|ModuleNotFoundError|KeyError|IndexError|ZeroDivisionError|RecursionError|UnboundLocalError|ReferenceError|RangeError|NoMethodError)\b`,
	`\b(?:NullPointer|NullReference|ClassNotFound|ClassCast|ArithmeticException|ArrayIndexOutOfBounds|IndexOutOfRange|IndexOutOfBounds|NumberFormat)(?:Exception)?\b|NoClassDefFoundError|NoSuchMethodError|UnsupportedClassVersionError`,
	`\bassert(?:ion)?\b.{0,40}\bfailed|failed assertion|AssertionError|assertion error`,
	`Java heap space|GC overhead limit|heap out of memory|OutOfMemoryError: Metaspace`,
	// A part that is not in the image, or that does not fit it.
	`cannot find module|no module named|module not found|ERR_MODULE_NOT_FOUND|cannot find package|could not find or load main class|no main manifest attribute|error while loading shared libraries|version .GLIBC\S* not found|exec format error`,
	`command not found|executable file not found|\bsh: .*: not found$|can't open file '`,
	// A setting that is missing or wrong.
	`\b(?:missing|undefined|unset|unknown|unrecogni[sz]ed|unsupported|invalid|illegal|duplicate|bad|no such|no)\b (?:\w+ ){0,3}?` + setting + `\b`,
	`\b` + setting + `\b.{0,60}\b` + lacks + `\b`,
	`\b(?:is|are|was|were) not (?:set|configured|specified|defined)\b`,
	`\b[A-Z][A-Z0-9]*(?:_[A-Z0-9]+)+\b["'` + "`" + `]?:? ` + lacks + `\b`,
	`\b(?:missing|required|must set|please set|you must (?:set|specify)|need to specify)\b.{0,20}\b(?-i:[A-Z][A-Z0-9]*(?:_[A-Z0-9]+)+)\b`,
	`\boption is not specified\b|flag provided but not defined|invalid value .{0,60}for (?:flag|option|argument)`,
	`\bsyntax error\b|\bpars(?:e|ing)\b .{0,40}\b(?:config\w*|ya?ml|toml|ini|flags?|arguments?)\b|ya?ml: (?:line|unmarshal|mapping|did not)|toml: line`,
}, "|"))

// outsideRE matches a line about something outside of the process: a connection, a
// name, a login, a disk, a clock. When any line does, the ones that ownRE knows can
// be what followed from it.
var outsideRE = regexp.MustCompile(`(?i)connection (?:refused|reset|timed out|closed|attempt failed|error)|timed out|\btimeout (?:connecting|waiting|exceeded|expired|while|after|of)\b|timeout ?(?:error|exception)|: timeout\b|(?:i/o|read|connect|connection|request|gateway) timeout|deadline exceeded|no such host|name resolution|bad address|unreachable|no route to host|` +
	`(?:could not|cannot|can't|unable to|failed to|failure|error) (?:connect|reach|resolv|fetch|renew|acquir|download)|connect(?:ion)? to .{0,60}failed|fetch failed|broken pipe|unexpected EOF|` +
	`\b(?:ECONN\w+|ENOTFOUND|EAI_AGAIN|EPIPE|ENOSPC|EROFS|EIO|EDQUOT|EMFILE)\b|dial tcp|server misbehaving|UnknownHost|not resolve|\blookup \S+ on |in JSON at position|is not valid JSON|` +
	`x509|certificate|tls handshake|status(?: code)?:? 50\d|\b429\b|too many requests|rate limit|token (?:used before|is expired|has expired)|authentication failed|access denied|unauthorized|forbidden|` +
	`no space left|quota exceeded|read-only file system|i/o error|input/output error|stale file handle|too many open files|cannot allocate memory|resource temporarily unavailable`)

// lastWords reads why a process ended out of its logs. own is set when the line
// names the process itself, and outside when any line names something else.
func lastWords(logs []model.Observation) (line string, own, outside bool) {
	for _, o := range logs {
		for _, l := range analyze.PayloadStrings(o.Payload, "lines") {
			outside = outside || outsideRE.MatchString(l)
		}
		if l, ok := analyze.ErrorLine(o); ok {
			line, own = l, ownRE.MatchString(l)
		}
		// "PORT is not set" has none of the words of an error.
		if l := analyze.LastLine(o); !own && ownRE.MatchString(l) && !analyze.SaysNoError(l) {
			line, own = l, true
		}
	}
	return line, own && !outside, outside
}
