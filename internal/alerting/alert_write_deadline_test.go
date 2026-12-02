package alerting

import (
	"context"
	"testing"
	"time"
)

func TestAlertWriteDeadlineReservesReturnMargin(t *testing.T) {
	ctx, cancel := newAlertWriteContext(context.Background())
	defer cancel()

	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("alert write context has no deadline")
	}
	if remaining := time.Until(deadline); remaining > alertWriteRequestTimeout+100*time.Millisecond {
		t.Fatalf("alert write context has %s remaining; want at most %s", remaining, alertWriteRequestTimeout)
	}
}
