package pg

import (
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// RequireVerifiedTLS reports whether a production DSN verifies the server
// certificate and host name. Laboratory DSNs may still use sslmode=disable.
func RequireVerifiedTLS(dsn string) error {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return HideDSN(err)
	}
	if cfg.TLSConfig == nil {
		return errors.New("pg: production requires sslmode=verify-full")
	}
	if cfg.TLSConfig.InsecureSkipVerify {
		return errors.New("pg: production requires sslmode=verify-full, which checks the server certificate and host name")
	}
	if cfg.TLSConfig.ServerName == "" {
		return fmt.Errorf("pg: production TLS needs a host name to verify")
	}
	return nil
}
