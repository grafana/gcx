package cloudcli

import (
	"slices"
	"testing"
)

func TestRedactArgs(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want []string
	}{
		{"separate value, password", []string{"--password", "hunter2"}, []string{"--password", "***"}},
		{"inline value, password", []string{"--password=hunter2"}, []string{"--password=***"}},
		{"separate value, secret", []string{"--client-secret", "s3"}, []string{"--client-secret", "***"}},
		{"inline value, secret", []string{"--client-secret=s3"}, []string{"--client-secret=***"}},
		{"separate value, token", []string{"--sas-token", "t0k"}, []string{"--sas-token", "***"}},
		{"inline value, token", []string{"--session-token=t0k"}, []string{"--session-token=***"}},
		{"separate value, key", []string{"--account-key", "k3y"}, []string{"--account-key", "***"}},
		{"inline value, key", []string{"--account-key=k3y"}, []string{"--account-key=***"}},
		{"case-insensitive name", []string{"--Client-SECRET", "s3"}, []string{"--Client-SECRET", "***"}},
		{"secret flag last, no value", []string{"ad", "app", "--password"}, []string{"ad", "app", "--password"}},
		{"only the value after a secret flag is masked", []string{"--password", "x", "--display-name", "svc"}, []string{"--password", "***", "--display-name", "svc"}},
		{"harmless flag stays readable", []string{"--display-name=svc", "--id", "abc"}, []string{"--display-name=svc", "--id", "abc"}},
		{"secret word in the value, not the name, is not masked", []string{"--display-name=my-secret-app"}, []string{"--display-name=my-secret-app"}},
		{"secret word in a separate value is not masked", []string{"--display-name", "token-service"}, []string{"--display-name", "token-service"}},
		{"positional is untouched", []string{"account", "show"}, []string{"account", "show"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := redactArgs(tc.args); !slices.Equal(got, tc.want) {
				t.Fatalf("redactArgs(%q) = %q, want %q", tc.args, got, tc.want)
			}
		})
	}
}

func TestRejectShortFlags(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr bool
	}{
		{"long flags only", []string{"account", "show", "--output", "json"}, false},
		{"allowed -o", []string{"account", "show", "-o", "json"}, false},
		{"allowed -o inline", []string{"-o=json"}, false},
		{"-p is rejected", []string{"login", "-p", "pw"}, true},
		{"-p inline is rejected", []string{"login", "-p=pw"}, true},
		{"unknown short flag after allowed one", []string{"-o", "json", "-u", "me"}, true},
		{"combined short flags are rejected", []string{"-op"}, true},
		{"negative number value is not a flag", []string{"--limit", "-1"}, false},
		{"lone dash is not a flag", []string{"-"}, false},
		{"double dash is not a short flag", []string{"--"}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := rejectShortFlags(tc.args); (err != nil) != tc.wantErr {
				t.Fatalf("rejectShortFlags(%q) error = %v, wantErr %v", tc.args, err, tc.wantErr)
			}
		})
	}
}
