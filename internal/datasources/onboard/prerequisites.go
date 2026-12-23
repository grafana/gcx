package onboard

// PrerequisiteChecker represents a single prerequisite check
type PrerequisiteChecker struct {
	Name        string
	Description string
	Check       func() (bool, string) // Returns (passed, details)
}
