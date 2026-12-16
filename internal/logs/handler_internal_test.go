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
		{"bare escape", "remote says \x1b", `"remote says "`},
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
		{"trailing escape", "end\x1b", "end"},
		{"parameter after intermediate", "p \x1b[ 100% 200 / 300 done", "p 100% 200 / 300 done"},
		{"CSI with intermediate and final byte", "a\x1b[1 qb", "ab"},
		{"bidi override", "file \u202egnp.exe", "file gnp.exe"},
		{"bidi isolate", "a\u2066b\u2069c", "abc"},
		{"bidi marks", "a\u200eb\u200fc\u061cd", "abcd"},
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

func TestHandlerSanitisesReplacedMessage(t *testing.T) {
	var buf bytes.Buffer
	opts := &Options{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		switch a.Key {
		case slog.LevelKey:
			return slog.Attr{}
		case slog.MessageKey:
			return slog.Any(a.Key, []string{a.Value.String()})
		}
		return a
	}}
	slog.New(NewHandler(&buf, opts)).Info("a\x1b[2Jb\u202ec")
	if got, want := buf.String(), "[abc] \n"; got != want {
		t.Fatalf("output %q, want %q", got, want)
	}
}
