package config

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	clientpg "github.com/techorionai/constellation-platform-go/clients/postgres"
	platformconfig "github.com/techorionai/constellation-platform-go/config"
)

// Limits of the --timeout flag of the operator subcommands.
const (
	// CLITimeoutDefault is the default total time limit of a subcommand.
	CLITimeoutDefault = 60 * time.Second
	// CLITimeoutMin is the shortest permitted time limit.
	CLITimeoutMin = time.Second
	// CLITimeoutMax is the longest permitted time limit.
	CLITimeoutMax = 10 * time.Minute
	// cliServerLimitMax is the longest lock_timeout and statement_timeout.
	cliServerLimitMax = 30 * time.Second
)

// ValidateCLITimeout checks that d is in the permitted range of --timeout.
func ValidateCLITimeout(d time.Duration) error {
	if d < CLITimeoutMin || d > CLITimeoutMax {
		return fmt.Errorf("--timeout must be from %s to %s", CLITimeoutMin, CLITimeoutMax)
	}
	return nil
}

// errCLIURL is the error for a database URL that does not parse. It has no part
// of the URL, because the URL has the password.
var errCLIURL = errors.New("the database URL is not valid")

// WithCLILimits returns a copy of db with lock_timeout and statement_timeout
// in the query of the URL. The value is timeout, with a maximum of 30 seconds.
// A key that the URL already has keeps its value. The input does not change.
func WithCLILimits(db clientpg.Config, timeout time.Duration) (clientpg.Config, error) {
	u, err := url.Parse(db.URL.Reveal())
	if err != nil {
		return db, errCLIURL
	}
	limit := min(timeout, cliServerLimitMax)
	value := fmt.Sprintf("%dms", limit.Milliseconds())
	// Keep the original query as it is. Add only the keys that are missing.
	q := u.Query()
	var add []string
	for _, key := range []string{"lock_timeout", "statement_timeout"} {
		if !q.Has(key) {
			add = append(add, key+"="+value)
		}
	}
	if len(add) > 0 {
		if u.RawQuery != "" {
			add = append([]string{u.RawQuery}, add...)
		}
		u.RawQuery = strings.Join(add, "&")
	}
	db.URL = platformconfig.Secret(u.String())
	return db, nil
}
