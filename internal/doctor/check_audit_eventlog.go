package doctor

// checkAuditEventLog reports audit records going to an unregistered Event Log
// source (#585).
//
// They are still written, in full, and forwarders still collect them: the
// registration only tells Event Viewer how to render them. Unregistered, every
// entry opens with "the description for Event ID ... cannot be found", which
// is the first thing a security team sees and reads as broken. Registering
// writes HKLM, so install does it only when run elevated.
func checkAuditEventLog() Check {
	c := Check{Name: "audit-eventlog", Title: "audit records in the Event Log"}
	c.Run = func(f Facts) Result {
		switch {
		case !f.AuditEventLog:
			return result(c, Skip, "audit.eventlog is off")
		case f.EventSourceRegistered:
			return result(c, OK, "audit records go to the Application log under the registered source \"Skrog\"")
		}
		r := result(c, Warn, "audit records go to the Event Log, but the \"Skrog\" source is not registered")
		r.Detail = []string{
			"the records are written in full and forwarders collect them, but Event Viewer",
			"opens each one with \"the description for Event ID ... cannot be found\"",
		}
		r.Remedy = "register it once, from an elevated Windows PowerShell 5.1 (New-EventLog is not in PowerShell 7): " +
			"`New-EventLog -LogName Application -Source Skrog`."
		return r
	}
	return c
}
