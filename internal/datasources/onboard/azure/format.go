package azure

import (
	"fmt"
	"strings"
)

// FormatResult renders the outcome of an apply and the next steps.
func FormatResult(r Result) string {
	var b strings.Builder
	b.WriteString("\n")
	var next []string
	for _, a := range r.Accounts {
		switch a.Status {
		case AccountExists:
			fmt.Fprintf(&b, "%s: already onboarded, left unchanged\n", a.Subscription)
		case AccountCreated:
			parts := make([]string, 0, len(a.Datasources))
			for _, d := range a.Datasources {
				parts = append(parts, fmt.Sprintf("%s (%s)", d.Name, d.Health))
			}
			fmt.Fprintf(&b, "%s: created %s; client secret expires %s\n", a.Subscription, strings.Join(parts, ", "), a.SecretExpires)
		case AccountFailed:
			fmt.Fprintf(&b, "%s: failed at %q and rolled back: %s\n", a.Subscription, a.Step, a.Err)
		}
		if a.NextStep != "" {
			next = append(next, a.Subscription+": "+a.NextStep)
		}
	}
	if len(next) == 0 {
		b.WriteString("\nNext steps: none\n")
	} else {
		b.WriteString("\nNext steps:\n")
		for _, n := range next {
			fmt.Fprintf(&b, "  %s\n", n)
		}
	}
	return b.String()
}
