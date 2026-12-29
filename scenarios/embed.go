// Package scenarios embeds the recordings behind `kubetective demo`, so the
// demo runs from the released binary without a cluster or a checkout.
package scenarios

import "embed"

//go:embed live-commit-lowers-memory/record.jsonl missing-configmap-key/record.jsonl upstream-two-hops/record.jsonl
var Demo embed.FS
