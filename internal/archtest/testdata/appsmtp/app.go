// Package appsmtp is a fixture: an application layer file that imports the SMTP
// adapter.
package appsmtp

import "github.com/techorionai/constellation-email/internal/adapters/smtp"

// Sender is the SMTP sender.
type Sender = smtp.Sender
