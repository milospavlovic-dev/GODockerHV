package main

import (
	"path/filepath"
	"testing"

	"dockerhv/internal/auth"
)

func TestRoleHasToBeNamed(t *testing.T) {
	config := filepath.Join(t.TempDir(), "config.json")
	path := auth.UsersPath(config)
	if err := auth.Update(path, func(u *auth.Users) error { return u.Add("bob", auth.RoleOperator, "correct horse battery") }); err != nil {
		t.Fatal(err)
	}
	role := func() auth.Role {
		u, err := auth.LoadUsers(path)
		if err != nil {
			t.Fatal(err)
		}
		return u.List()[0].Role
	}
	if err := runUser([]string{"role", "bob", "--config", config}); err == nil {
		t.Errorf("role without --role was accepted")
	}
	if got := role(); got != auth.RoleOperator {
		t.Errorf("bob is %s, want operator", got)
	}
	if err := runUser([]string{"role", "bob", "--role", "admin", "--config", config}); err != nil {
		t.Errorf("role --role admin: %v", err)
	}
	if got := role(); got != auth.RoleAdmin {
		t.Errorf("bob is %s, want admin", got)
	}
}
