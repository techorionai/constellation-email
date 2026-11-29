// Package handlerident is a fixture. A handler has a provider word in a name.
package handlerident

var awsRegion = "us-east-1"

// Region returns the region.
func Region() string { return awsRegion }
