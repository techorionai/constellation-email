// Package gen holds the server code that oapi-codegen makes from the
// Constellation email contract.
package gen

//go:generate go tool oapi-codegen -config oapi-codegen.yaml ../../../../api/openapi/Constellation.Email.openapi.yaml
