package main

import "testing"

func TestAdminForOnlyAllowsThisMachine(t *testing.T) {
	admin, name, err := adminFor("postgres://postgres:postgres@localhost:5432/msr_core?sslmode=disable")
	if err != nil || name != "msr_core" || admin != "postgres://postgres:postgres@localhost:5432/postgres?sslmode=disable" {
		t.Fatalf("local: %q %q %v", admin, name, err)
	}
	for _, remote := range []string{
		"postgres://u:p@10.0.0.5:5432/msr_core",
		"postgres://u:p@db.icarri.lk:5432/msr_core",
	} {
		if _, _, err := adminFor(remote); err == nil {
			t.Errorf("%s: a remote database must be refused", remote)
		}
	}
	if _, _, err := adminFor(""); err == nil {
		t.Error("an empty URL must be refused")
	}
}
