package chair

import (
	"context"
	"testing"
	"time"
)

func TestReportContextOutlivesShutdownBriefly(t *testing.T) {
	chairCtx, stopChair := context.WithCancel(context.Background())
	ctx, cancel := reportContext(chairCtx)
	defer cancel()
	stopChair()
	select {
	case <-ctx.Done():
		t.Fatal("report context ended with the chair; it should get a grace period")
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("cancel did not end the report context")
	}
}
