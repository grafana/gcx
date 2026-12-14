package logs

import (
	"bytes"
	"log/slog"
	"testing"
)

func TestPrepareStringDoesNotIntroduceEscape(t *testing.T) {
	tests := []struct{ name, input, want string }{
		{"literal escape", `remote says \x1b[2J`, `"remote says \\x1b[2J"`},
		{"literal escape with quotes", `"\x1b[31mfailed\x1b[0m"`, `"\"\\x1b[31mfailed\\x1b[0m\""`},
		{"actual escape", "remote says \x1b[2J", `"remote says "`},
		{"single-byte CSI", "remote says \u009b2J", `"remote says "`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := prepareString(tt.input, true); got != tt.want {
				t.Fatalf("prepareString(%q) = %s, want %s", tt.input, got, tt.want)
			}
		})
	}
}

func TestHandlerSanitisesMessages(t *testing.T) {
	tests := []struct{ name, msg, want string }{
		{"plain", "pulled 3 dashboards", "pulled 3 dashboards"},
		{"escape sequence", "status \x1b[2Jdone", "status done"},
		{"single-byte CSI", "status \u009b2Jdone", "status done"},
		{"carriage return", "ok\rfake", "okfake"},
		{"bare escape", "a \x1b b", "a  b"},
		{"bare escape before a word", "status \x1b done here", "status  done here"},
		{"CSI with non-letter final byte", "a\x1b[2~b", "ab"},
		{"two-character escape", "a\x1bcb", "ab"},
		{"escape followed by escape", "\x1b\x1b[31mdone", "done"},
		{"escape followed by single-byte CSI", "\x1b\u009b2Jdone", "done"},
		{"charset escape", "a\x1b(Bb", "ab"},
		{"single-byte CSI with non-letter final byte", "a\u009b1@b", "ab"},
		{"newline and tab kept", "line one\n\tline two", "line one\n\tline two"},
		{"invalid byte kept", "body \xff after", "body \ufffd after"},
		{"replacement character kept", "body \ufffd after", "body \ufffd after"},
	}
	for _, tt := range tests {
		for _, withReplace := range []bool{false, true} {
			var buf bytes.Buffer
			opts := &Options{}
			if withReplace {
				opts.ReplaceAttr = func(_ []string, a slog.Attr) slog.Attr {
					if a.Key == slog.LevelKey {
						return slog.Attr{}
					}
					return a
				}
			}
			slog.New(NewHandler(&buf, opts)).Info(tt.msg)
			want := tt.want + " \n"
			if !withReplace {
				want = "INFO " + want
			}
			if got := buf.String(); got != want {
				t.Fatalf("%s (replace=%t): output %q, want %q", tt.name, withReplace, got, want)
			}
		}
	}
}
