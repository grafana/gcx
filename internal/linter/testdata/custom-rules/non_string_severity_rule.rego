package custom.gcx.rules.dashboard.custom.non_string_severity_rule

# METADATA
# title: Rule with a non-string severity annotation
# description: The severity annotation is a number, which is rejected when listing rules.
# custom:
#   severity: 5

report contains msg if {
	msg := "always fires"
}
