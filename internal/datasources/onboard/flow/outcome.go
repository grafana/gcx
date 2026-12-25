package flow

// Outcome says how an onboarding run ended.
type Outcome string

// How a run can end.
const (
	OutcomeApplied  Outcome = "applied"
	OutcomeDryRun   Outcome = "dry-run"
	OutcomeDeclined Outcome = "declined"
)
