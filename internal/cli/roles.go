package cli

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Role is one part of Rezify that a process can run. Small installs run all of them.
type Role string

// The roles from the core design (section 4).
const (
	RoleAPI       Role = "api"
	RolePlanner   Role = "planner"
	RoleWorker    Role = "worker"
	RoleScheduler Role = "scheduler"
	RoleRealtime  Role = "realtime"
)

var allRoles = []Role{RoleAPI, RolePlanner, RoleWorker, RoleScheduler, RoleRealtime}

// ParseRoles turns "api,worker" or "all" into a de-duplicated list in canonical order.
func ParseRoles(s string) ([]Role, error) {
	if strings.TrimSpace(s) == "" {
		return nil, errors.New("no roles given")
	}
	want := map[Role]bool{}
	for _, part := range strings.Split(s, ",") {
		r := Role(strings.TrimSpace(part))
		if r == "all" {
			for _, a := range allRoles {
				want[a] = true
			}
			continue
		}
		if !slices.Contains(allRoles, r) {
			return nil, fmt.Errorf("unknown role %q", r)
		}
		want[r] = true
	}
	out := make([]Role, 0, len(want))
	for _, r := range allRoles {
		if want[r] {
			out = append(out, r)
		}
	}
	return out, nil
}
