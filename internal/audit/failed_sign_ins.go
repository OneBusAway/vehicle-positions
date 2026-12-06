package audit

// FailedSignInAudit is what the audit log keeps of failed sign-ins: which way
// in, and how many the row is for. Never the email or the password typed.
type FailedSignInAudit struct {
	Via      string `json:"via"`
	Attempts int    `json:"attempts"`
}
