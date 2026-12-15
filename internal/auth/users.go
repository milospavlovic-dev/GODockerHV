// Package auth holds what service mode needs to let people in over the
// network: local users with bcrypt passwords, their sessions, login
// throttling and the TLS certificate. Desktop mode uses none of it.
package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"syscall"

	"golang.org/x/crypto/bcrypt"
)

type Role string

const (
	RoleAdmin    Role = "admin"
	RoleOperator Role = "operator"
)

// Allows reports whether r may do what needs at least role need.
func (r Role) Allows(need Role) bool {
	switch need {
	case RoleOperator:
		return r == RoleOperator || r == RoleAdmin
	case RoleAdmin:
		return r == RoleAdmin
	}
	return false
}

func ParseRole(s string) (Role, error) {
	switch Role(s) {
	case RoleAdmin, RoleOperator:
		return Role(s), nil
	}
	return "", fmt.Errorf("unknown role %q (use admin or operator)", s)
}

type User struct {
	Name string `json:"name"`
	Role Role   `json:"role"`
	Hash string `json:"hash"`
}

const MinPasswordLen = 8

var userNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,32}$`)

func ValidateUserName(name string) error {
	if !userNameRe.MatchString(name) {
		return fmt.Errorf("invalid user name %q: 1-32 letters, digits, '.', '_' or '-'", name)
	}
	return nil
}

// UsersPath returns users.json, a sibling of config.json.
func UsersPath(configPath string) string {
	return filepath.Join(filepath.Dir(configPath), "users.json")
}

// Users is users.json loaded into memory. Change it only inside Update:
// both the server and the `dockerhv user` CLI write the file.
type Users struct {
	path  string
	users []User
}

func LoadUsers(path string) (*Users, error) {
	u := &Users{path: path}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return u, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	if err := json.Unmarshal(data, &u.users); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	return u, nil
}

// save writes 0600: the file holds password hashes.
func (u *Users) save() error {
	sort.Slice(u.users, func(i, j int) bool { return u.users[i].Name < u.users[j].Name })
	data, err := json.MarshalIndent(u.users, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(u.path, data, 0o600)
}

// writeFileAtomic replaces path with data so that a crash or power loss
// leaves the old file or the new one, never a cut-off one: users.json or a
// TLS file that doesn't parse keeps service mode from starting at all.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return fmt.Errorf("writing %s: %w", tmp, err)
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return fmt.Errorf("writing %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("replacing %s: %w", path, err)
	}
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

// Update loads users.json fresh under an exclusive lock on users.json.lock
// and runs fn on it, so a change from the server and one from the CLI at
// the same moment can't overwrite each other.
func Update(path string, fn func(*Users) error) error {
	lock, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("opening lock for %s: %w", path, err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("locking %s: %w", path, err)
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	u, err := LoadUsers(path)
	if err != nil {
		return err
	}
	return fn(u)
}

func (u *Users) List() []User {
	return append([]User(nil), u.users...)
}

func (u *Users) find(name string) int {
	for i, x := range u.users {
		if x.Name == name {
			return i
		}
	}
	return -1
}

func hashPassword(password string) (string, error) {
	if len(password) < MinPasswordLen {
		return "", fmt.Errorf("password must have at least %d characters", MinPasswordLen)
	}
	if len(password) > 72 {
		return "", errors.New("password must have at most 72 bytes (bcrypt limit)")
	}
	h, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", fmt.Errorf("hashing password: %w", err)
	}
	return string(h), nil
}

func (u *Users) Add(name string, role Role, password string) error {
	if err := ValidateUserName(name); err != nil {
		return err
	}
	if u.find(name) >= 0 {
		return fmt.Errorf("user %q already exists", name)
	}
	h, err := hashPassword(password)
	if err != nil {
		return err
	}
	u.users = append(u.users, User{Name: name, Role: role, Hash: h})
	return u.save()
}

func (u *Users) SetPassword(name, password string) error {
	i := u.find(name)
	if i < 0 {
		return fmt.Errorf("no user %q", name)
	}
	h, err := hashPassword(password)
	if err != nil {
		return err
	}
	u.users[i].Hash = h
	return u.save()
}

func (u *Users) isLastAdmin(i int) bool {
	if u.users[i].Role != RoleAdmin {
		return false
	}
	admins := 0
	for _, x := range u.users {
		if x.Role == RoleAdmin {
			admins++
		}
	}
	return admins == 1
}

// SetRole refuses to demote the last admin, for the same reason as Delete.
func (u *Users) SetRole(name string, role Role) error {
	i := u.find(name)
	if i < 0 {
		return fmt.Errorf("no user %q", name)
	}
	if role != RoleAdmin && u.isLastAdmin(i) {
		return fmt.Errorf("%q is the last admin", name)
	}
	u.users[i].Role = role
	return u.save()
}

// Delete refuses to remove the last admin: nobody could manage users or
// VMs over the network afterwards.
func (u *Users) Delete(name string) error {
	i := u.find(name)
	if i < 0 {
		return fmt.Errorf("no user %q", name)
	}
	if u.isLastAdmin(i) {
		return fmt.Errorf("%q is the last admin", name)
	}
	u.users = append(u.users[:i], u.users[i+1:]...)
	return u.save()
}

// dummyHash is compared against when the user doesn't exist, so a login
// for an unknown name takes as long as one with a wrong password and the
// timing doesn't reveal which names exist.
var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("not-a-real-password"), bcrypt.DefaultCost)

// Verify returns the user if name and password match.
func (u *Users) Verify(name, password string) (User, bool) {
	i := u.find(name)
	if i < 0 {
		bcrypt.CompareHashAndPassword(dummyHash, []byte(password))
		return User{}, false
	}
	if bcrypt.CompareHashAndPassword([]byte(u.users[i].Hash), []byte(password)) != nil {
		return User{}, false
	}
	return u.users[i], true
}
