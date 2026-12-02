package alerting

import "testing"

func TestAlertWriteDeadlineReservesReturnMargin(t *testing.T) {
	if alertWriteRequestTimeout > alertWriteTimeout-alertWriteReturnMargin {
		t.Fatalf("request timeout %s leaves less than the %s return margin in the %s write budget",
			alertWriteRequestTimeout, alertWriteReturnMargin, alertWriteTimeout)
	}
}
