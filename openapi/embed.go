// Package openapi embeds the API contract so the server, tests and SDK generators read one file.
package openapi

import _ "embed"

// Spec is the OpenAPI document in openapi/rezify.yaml.
//
//go:embed rezify.yaml
var Spec []byte
