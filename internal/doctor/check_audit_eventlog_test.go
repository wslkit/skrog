package doctor

import "testing"

func TestCheckAuditEventLog(t *testing.T) {
	c := checkAuditEventLog()
	for _, tc := range []struct {
		on, registered bool
		want           Status
	}{
		{false, false, Skip},
		{false, true, Skip},
		{true, true, OK},
		{true, false, Warn},
	} {
		got := c.Run(Facts{AuditEventLog: tc.on, EventSourceRegistered: tc.registered})
		if got.Status != tc.want {
			t.Errorf("on=%v registered=%v: %v, want %v (%s)", tc.on, tc.registered, got.Status, tc.want, got.Summary)
		}
	}
}
