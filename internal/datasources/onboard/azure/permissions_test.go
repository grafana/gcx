package azure_test

import (
	"testing"

	"github.com/grafana/gcx/internal/datasources/onboard/azure"
)

func TestAllows(t *testing.T) {
	t.Parallel()
	owner := []azure.Permission{{Actions: []string{"*"}, NotActions: []string{"Microsoft.Authorization/*/Delete", "Microsoft.Authorization/*/Write"}}}
	rbacAdmin := []azure.Permission{{Actions: []string{"Microsoft.Authorization/roleAssignments/write", "Microsoft.Authorization/roleAssignments/delete"}}}
	contributor := []azure.Permission{{Actions: []string{"*"}, NotActions: []string{"Microsoft.Authorization/*/write"}}}
	tests := []struct {
		name   string
		perms  []azure.Permission
		action string
		want   bool
	}{
		{name: "no permissions", action: "Microsoft.Authorization/roleAssignments/write"},
		{name: "exact match", perms: rbacAdmin, action: "Microsoft.Authorization/roleAssignments/write", want: true},
		{name: "case insensitive", perms: rbacAdmin, action: "microsoft.authorization/ROLEASSIGNMENTS/write", want: true},
		{name: "wildcard action", perms: owner, action: "Microsoft.Insights/metrics/read", want: true},
		{name: "notActions removes role assignment write", perms: contributor, action: "Microsoft.Authorization/roleAssignments/write"},
		{name: "notActions wildcard in the middle", perms: owner, action: "Microsoft.Authorization/roleAssignments/write"},
		{name: "unrelated action", perms: rbacAdmin, action: "Microsoft.Insights/metrics/read"},
		{name: "suffix wildcard", perms: []azure.Permission{{Actions: []string{"*/read"}}}, action: "Microsoft.Insights/metrics/read", want: true},
		{name: "suffix wildcard rejects write", perms: []azure.Permission{{Actions: []string{"*/read"}}}, action: "Microsoft.Insights/metrics/write"},
		{name: "any entry may allow", perms: append(append([]azure.Permission{}, contributor...), rbacAdmin...), action: "Microsoft.Authorization/roleAssignments/write", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := azure.Allows(tt.perms, tt.action); got != tt.want {
				t.Errorf("Allows = %v, want %v", got, tt.want)
			}
		})
	}
}
