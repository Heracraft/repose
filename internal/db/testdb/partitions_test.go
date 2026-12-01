package testdb_test

import (
	"context"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/db/testdb"
)

// ENG-336: a test database takes rows from the first day of last month
// to the end of next month, so a test that writes samples a few hours
// back passes in the first hours of a month too.
func TestPartitionsCoverLastMonth(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	now := time.Now().UTC()
	first := time.Date(now.Year(), now.Month()-1, 1, 0, 0, 0, 0, time.UTC)
	for _, table := range []string{"meter_samples", "proc_samples"} {
		var n int
		err := pool.QueryRow(ctx, "select count(*) from pg_inherits i join pg_class c on c.oid = i.inhrelid where c.relname = $1", table+"_"+first.Format("2006_01")).Scan(&n)
		if err != nil || n != 1 {
			t.Fatalf("%s has no partition for %s (%d, %v)", table, first.Format("2006-01"), n, err)
		}
	}
}
