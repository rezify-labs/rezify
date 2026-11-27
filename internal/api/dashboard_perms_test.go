package api

import "testing"

// Every procedure a key can call is declared for members too (the dashboard reaches the
// same services), so a new method cannot be served to sessions without a decision.
func TestEveryServerProcedureHasADashboardPermission(t *testing.T) {
	for proc := range procedureScopes {
		if _, ok := procedurePermissions[proc]; !ok {
			t.Errorf("%s has a key scope but no dashboard permission", proc)
		}
	}
}
