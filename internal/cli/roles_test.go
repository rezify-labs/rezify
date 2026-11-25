package cli

import (
	"slices"
	"testing"
)

func TestParseRoles(t *testing.T) {
	all := []Role{RoleAPI, RolePlanner, RoleWorker, RoleScheduler, RoleRealtime}
	tests := []struct {
		in      string
		want    []Role
		wantErr bool
	}{
		{in: "all", want: all},
		{in: "worker,api", want: []Role{RoleAPI, RoleWorker}},
		{in: "api,api", want: []Role{RoleAPI}},
		{in: " api , worker ", want: []Role{RoleAPI, RoleWorker}},
		{in: "api,all", want: all},
		{in: "", wantErr: true},
		{in: "api,bogus", wantErr: true},
	}
	for _, tt := range tests {
		got, err := ParseRoles(tt.in)
		if tt.wantErr {
			if err == nil {
				t.Errorf("ParseRoles(%q) = %v, want error", tt.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseRoles(%q) error: %v", tt.in, err)
			continue
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("ParseRoles(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}
