// Package docs carries the API description, so the server can serve it.
package docs

import _ "embed"

//go:embed openapi.yaml
var OpenAPI []byte
