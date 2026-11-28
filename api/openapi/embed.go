// Package openapi holds the copies of the files of constellation-contracts
// that the service reads at run time: the OpenAPI file, for the
// x-required-scopes values of the operations, the permission manifest of the
// email service, and the event type registration of the email service.
package openapi

import "embed"

// Spec is the OpenAPI file of constellation-contracts.
//
//go:embed Constellation.Email.openapi.yaml
var Spec []byte

// Files holds the permission manifest as email-manifest.json and the event
// type registration as email-event-types.json.
//
//go:embed email-manifest.json email-event-types.json
var Files embed.FS

// Paths of the files in Files.
const (
	// EmailManifestPath is the path of the permission manifest.
	EmailManifestPath = "email-manifest.json"
	// EmailEventTypesPath is the path of the event type registration.
	EmailEventTypesPath = "email-event-types.json"
)
