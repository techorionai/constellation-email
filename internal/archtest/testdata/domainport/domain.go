// Package domainport is a fixture: a domain file that imports a port.
package domainport

import "github.com/techorionai/constellation-email/internal/ports/mailsender"

// Capabilities are the capabilities of a provider.
type Capabilities = mailsender.Capabilities
