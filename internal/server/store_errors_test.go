package server

import (
	"context"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/Abolfazlrwm/rategate/internal/algorithms"
)

func TestServer_StoreErrorsAreCounted(t *testing.T) {
	core, _ := newTestServer(t)
	counter := core.metrics.StoreErrors

	// Validation errors are the caller's fault and are not store errors.
	_, _ = core.Check(context.Background(), CheckRequest{Key: "k", Algorithm: "tokenbucket"}, time.Now())
	if got := testutil.ToFloat64(counter.WithLabelValues("memory", "check")); got != 0 {
		t.Fatalf("validation error counted as a store error: %v", got)
	}

	core.store = errStore{}
	for _, failOpen := range []bool{false, true} {
		core.cfg.Store.FailOpen = failOpen
		_, _ = core.Check(context.Background(), CheckRequest{
			Key: "k", Algorithm: "tokenbucket", Policy: algorithms.Policy{Limit: 1, RefillPerSecond: 1},
		}, time.Now())
	}
	if got := testutil.ToFloat64(counter.WithLabelValues("err", "check")); got != 2 {
		t.Fatalf("store_errors_total{check}=%v want 2 (failed open or not)", got)
	}

	core.store = resetFailStore{}
	_, _ = core.ResetKey(context.Background(), "k", "tokenbucket")
	if got := testutil.ToFloat64(counter.WithLabelValues("err", "reset")); got != 1 {
		t.Fatalf("store_errors_total{reset}=%v want 1", got)
	}
}
