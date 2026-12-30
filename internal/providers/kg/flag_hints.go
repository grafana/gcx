package kg

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/grafana/gcx/internal/gcxerrors"
	kgquery "github.com/grafana/gcx/internal/query/kg"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// insightValueHint is the usage message for a --insight flag with no value.
const insightValueHint = "use --insight any to match any insight, or --insight key=value"

// withFlagErrorHint gives cmd a focused usage message for the flag errors that
// hint returns a message for. Other flag errors keep the parent's handling.
func withFlagErrorHint(cmd *cobra.Command, hint func(error) string) {
	cmd.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		if msg := hint(err); msg != "" {
			// No cause: the root handler would read the pflag error again
			// and print its generic message instead.
			err = gcxerrors.NewCommandUsageError(c, msg, nil)
		}
		if cmd.HasParent() {
			return cmd.Parent().FlagErrorFunc()(c, err)
		}
		return err
	})
}

// insightNeedsValue explains a bare --insight at the end of the arguments.
func insightNeedsValue(err error) string {
	if required, ok := errors.AsType[*pflag.ValueRequiredError](err); ok && required.GetFlag().Name == "insight" {
		return "--insight needs a value; " + insightValueHint
	}
	return ""
}

// rejectTimeFlags makes --from, --to and --since on a command that reads no
// time window fail with a message that says so, instead of "unknown flag".
func rejectTimeFlags(cmd *cobra.Command) {
	withFlagErrorHint(cmd, func(err error) string {
		notExist, ok := errors.AsType[*pflag.NotExistError](err)
		if !ok || notExist.GetSpecifiedShortnames() != "" {
			return ""
		}
		switch name := notExist.GetSpecifiedName(); name {
		case "from", "to", "since":
			return fmt.Sprintf("'%s' does not take a time window (--%s): what it shows does not change with time, so run it without --from, --to or --since. 'meta schema', 'meta scopes' and 'meta all' take a window", cmd.CommandPath(), name)
		}
		return ""
	})
}

// cypherLimitRE matches a LIMIT clause, not a property such as n.limit.
var cypherLimitRE = regexp.MustCompile(`(?i)(?:^|[^.\w])LIMIT\b`)

// cypherCode returns query with its string literals, quoted names and comments
// blanked out, and whether it has a line comment, which would hide text
// appended to it.
func cypherCode(query string) (string, bool) {
	var b strings.Builder
	hasLineComment := false
	for i := 0; i < len(query); i++ {
		switch c := query[i]; {
		case c == '\'' || c == '"' || c == '`':
			for i++; i < len(query) && query[i] != c; i++ {
				if query[i] == '\\' && c != '`' {
					i++
				}
			}
			b.WriteByte(' ')
		case strings.HasPrefix(query[i:], "//"):
			hasLineComment = true
			for i < len(query) && query[i] != '\n' {
				i++
			}
			b.WriteByte(' ')
		case strings.HasPrefix(query[i:], "/*"):
			end := strings.Index(query[i+2:], "*/")
			if end < 0 {
				i = len(query)
			} else {
				i += end + 3
			}
			b.WriteByte(' ')
		default:
			b.WriteByte(c)
		}
	}
	return b.String(), hasLineComment
}

// cypherQueryError adds a corrected example to a CYPHER_LIMIT_REQUIRED
// refusal. The query is never changed and sent again: the caller picks n.
func cypherQueryError(query string, err error) error {
	apiErr, ok := errors.AsType[*kgquery.APIError](err)
	if !ok || apiErr.Code != "CYPHER_LIMIT_REQUIRED" {
		return err
	}
	code, hasLineComment := cypherCode(query)
	var suggestion string
	switch {
	case cypherLimitRE.MatchString(code):
		suggestion = "Use a literal integer, such as LIMIT 50; parameters and expressions are not accepted"
	case hasLineComment:
		suggestion = "Add LIMIT n, such as LIMIT 50, at the end of the query on a new line, or before the trailing // comment"
	default:
		suggestion = "Add LIMIT n at the end, for example: " + strings.TrimRight(strings.TrimSpace(query), "; \t\n") + " LIMIT 50"
	}
	return gcxerrors.DetailedError{
		Summary: "the graph query needs a literal LIMIT (CYPHER_LIMIT_REQUIRED)",
		Details: "Every query needs one, also a count such as MATCH (n) RETURN count(n) AS total LIMIT 1. The cap is 300 rows unless the stack sets another.",
		Parent:  err,
		Suggestions: []string{
			suggestion,
			"Run 'gcx kg graph query --help' for the supported Cypher and more examples",
		},
	}
}
