package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"sautihealth.com/sauti/internal/audit"
	"sautihealth.com/sauti/internal/platform/pg"
	"sautihealth.com/sauti/internal/platform/pg/auditstore"
	"sautihealth.com/sauti/internal/platform/pg/opstore"
)

// cmdVerifyCoverage compares the operational store's records with their entries
// in the ledger (ADR-0071). It prints IDs and codes only.
func cmdVerifyCoverage(ctx context.Context, args []string, out io.Writer) error {
	fs := flags("verify-coverage")
	dsn := dsnFlag(fs, "op_readonly DSN")
	auditDSN := fs.String("audit-dsn", "", "audit_reader DSN (default $SAUTI_AUDIT_DSN)")
	olderThan := fs.Duration("older-than", 5*time.Minute, "leave out younger records: the relay may not have delivered them yet")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *auditDSN == "" {
		*auditDSN = os.Getenv("SAUTI_AUDIT_DSN")
	}
	if *dsn == "" || *auditDSN == "" {
		return errors.New("two DSNs are required: --dsn or SAUTI_DSN (op_readonly), and --audit-dsn or SAUTI_AUDIT_DSN (audit_reader)")
	}
	if *olderThan < 0 {
		return errors.New("--older-than must not be negative")
	}
	op, err := pg.Connect(ctx, *dsn, "sautictl", 2)
	if err != nil {
		return err
	}
	defer op.Close()
	ledger, err := pg.Connect(ctx, *auditDSN, "sautictl", 2)
	if err != nil {
		return err
	}
	defer ledger.Close()
	c, err := audit.VerifyCoverage(ctx, opstore.New(op), auditstore.New(ledger), *olderThan)
	if err != nil {
		return err
	}
	for _, g := range c.First {
		fmt.Fprintln(out, g)
	}
	fmt.Fprintf(out, "records before %s: entries queued=%d in the ledger=%d gaps=%d\n", c.Before.UTC().Format(time.RFC3339), c.Queued, c.Entries, c.Gaps)
	if c.Gaps > 0 {
		return fmt.Errorf("COVERAGE FAILED: %d gaps (runbook: docs/runbooks/audit-ledger-verification-failure.md)", c.Gaps)
	}
	fmt.Fprintln(out, "coverage OK")
	return nil
}
