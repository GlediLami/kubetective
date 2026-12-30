package scan

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/GlediLami/kubetective/internal/model"
)

// An operator works with an account of its own. When the provider or the API server
// refuses that account, nobody can repair it in the custom resource.
var deniedREs = []*regexp.Regexp{
	// AWS: "User: arn:aws:sts::1:assumed-role/x/y is not authorized to perform: s3:CreateBucket on resource: z"
	regexp.MustCompile(`(?i)\b(?:user|role|principal):? "?([^\s"]+)"? is not authorized to perform:? "?([\w:.*/-]*\w)`),
	// Google: "x@y.iam.gserviceaccount.com does not have storage.buckets.create access"
	regexp.MustCompile(`(?i)([\w.-]+@[\w.-]+gserviceaccount\.com) does not have ([\w.]*\w)`),
	// Azure: "The client 'x' with object id 'y' does not have authorization to perform action 'z'"
	regexp.MustCompile(`(?i)the client '([^']+)' .{0,120}does not have authorization to perform action '([^']+)'`),
	// Kubernetes: `User "system:serviceaccount:a:b" cannot create resource "x"`
	regexp.MustCompile(`User "([^"]+)" cannot (\w+ resource "[^"]+")`),
}

// refusedAccount returns the account of the operator that a message says was refused,
// and the right that it lacks. A ServiceAccount next to the object belongs to whoever
// made the object, so it does not count.
func refusedAccount(message, namespace string) (account, right string, ok bool) {
	for _, re := range deniedREs {
		if m := re.FindStringSubmatch(message); m != nil {
			own := namespace != "" && strings.HasPrefix(m[1], "system:serviceaccount:"+namespace+":")
			return m[1], strings.ReplaceAll(m[2], `"`, ""), !own
		}
	}
	return "", "", false
}

// whoFor says who has to act on a custom resource, and what to do next.
func whoFor(f customFault, describe string) (*model.Who, string) {
	if account, right, ok := refusedAccount(strings.Join(strings.Fields(f.message), " "), f.id.namespace); ok {
		return &model.Who{Side: model.SideSetup, Reason: "The account of the operator is refused. Its rights are not set in the custom resource."},
			fmt.Sprintf("ask whoever runs the operator to give %s the right %s", account, right)
	}
	return &model.Who{Side: model.SideUnclear, Reason: "The custom resource is not ready. Its own settings or its operator can be the reason."},
		fmt.Sprintf("read the status and the events of %s, and correct what they name: %s. If they say too little, read the log of its operator", f.id.ref(), describe)
}
