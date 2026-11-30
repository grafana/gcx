package custom.pkg.rules.dashboard.custom.non_string_severity_rule

# METADATA
# title: Rule with a non-string severity annotation
# description: The severity annotation is a number, which must not crash rule listing.
# custom:
#   severity: 5

deny contains msg if {
	false
	msg := "never"
}
