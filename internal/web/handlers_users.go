package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"dockerhv/internal/auth"
)

func (s *Server) currentUser(r *http.Request) string {
	user, _ := r.Context().Value(userKey).(string)
	return user
}

// decodeUserBody refuses desktop mode, where there are no users, and a
// body too large for a few names and passwords.
func (s *Server) decodeUserBody(w http.ResponseWriter, r *http.Request, body any) bool {
	if s.auth == nil {
		http.Error(w, "users exist only in service mode", http.StatusNotFound)
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := json.NewDecoder(r.Body).Decode(body); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return false
	}
	return true
}

// checkPassword re-verifies a logged-in user's own password before a
// change to users, throttled so an open session left on someone's screen
// can't be used to guess the password. Its user key is its own, so failed
// logins from elsewhere can't block a user who is already logged in.
func (s *Server) checkPassword(w http.ResponseWriter, r *http.Request, user, password string) bool {
	now := time.Now()
	keys := []string{"ip:" + clientIP(r), "session:" + user}
	if wait := s.auth.throttle.Try(keys, now); wait > 0 {
		http.Error(w, fmt.Sprintf("too many failed attempts, try again in %d s", int(wait.Seconds())+1), http.StatusTooManyRequests)
		return false
	}
	users, err := s.auth.users.get()
	if err != nil {
		http.Error(w, "users unavailable: "+err.Error(), http.StatusInternalServerError)
		return false
	}
	if _, ok := users.Verify(user, password); !ok {
		http.Error(w, "your password is wrong", http.StatusForbidden)
		return false
	}
	s.auth.throttle.Succeed(keys...)
	return true
}

func (s *Server) updateUsers(w http.ResponseWriter, fn func(*auth.Users) error) bool {
	err := auth.Update(s.auth.users.path, fn)
	s.auth.users.invalidate()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	if s.auth == nil {
		http.Error(w, "users exist only in service mode", http.StatusNotFound)
		return
	}
	users, err := s.auth.users.get()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	type entry struct {
		Name string    `json:"name"`
		Role auth.Role `json:"role"`
	}
	out := []entry{}
	for _, u := range users.List() {
		out = append(out, entry{u.Name, u.Role})
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

func (s *Server) handleAddUser(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name          string `json:"name"`
		Role          string `json:"role"`
		Password      string `json:"password"`
		AdminPassword string `json:"admin_password"`
	}
	if !s.decodeUserBody(w, r, &body) {
		return
	}
	role, err := auth.ParseRole(body.Role)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !s.checkPassword(w, r, s.currentUser(r), body.AdminPassword) {
		return
	}
	if s.updateUsers(w, func(u *auth.Users) error { return u.Add(body.Name, role, body.Password) }) {
		w.WriteHeader(http.StatusNoContent)
	}
}

// notSelf keeps an admin from demoting, deleting or resetting themselves
// here: another admin does that, so nobody locks themselves out by a
// slip. Their own password goes through Change password.
func (s *Server) notSelf(w http.ResponseWriter, r *http.Request, what string) bool {
	if r.PathValue("name") == s.currentUser(r) {
		http.Error(w, fmt.Sprintf("you can't %s yourself; another admin can", what), http.StatusBadRequest)
		return false
	}
	return true
}

func (s *Server) handleSetUserRole(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Role          string `json:"role"`
		AdminPassword string `json:"admin_password"`
	}
	if !s.decodeUserBody(w, r, &body) || !s.notSelf(w, r, "change the role of") {
		return
	}
	role, err := auth.ParseRole(body.Role)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !s.checkPassword(w, r, s.currentUser(r), body.AdminPassword) {
		return
	}
	if s.updateUsers(w, func(u *auth.Users) error { return u.SetRole(r.PathValue("name"), role) }) {
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) handleResetUserPassword(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Password      string `json:"password"`
		AdminPassword string `json:"admin_password"`
	}
	if !s.decodeUserBody(w, r, &body) || !s.notSelf(w, r, "reset the password of") {
		return
	}
	if !s.checkPassword(w, r, s.currentUser(r), body.AdminPassword) {
		return
	}
	if s.updateUsers(w, func(u *auth.Users) error { return u.SetPassword(r.PathValue("name"), body.Password) }) {
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AdminPassword string `json:"admin_password"`
	}
	if !s.decodeUserBody(w, r, &body) || !s.notSelf(w, r, "delete") {
		return
	}
	if !s.checkPassword(w, r, s.currentUser(r), body.AdminPassword) {
		return
	}
	if s.updateUsers(w, func(u *auth.Users) error { return u.Delete(r.PathValue("name")) }) {
		w.WriteHeader(http.StatusNoContent)
	}
}

// handleChangeOwnPassword ends the user's other sessions (their stamp no
// longer matches) and gives this tab a fresh one, so it stays logged in.
func (s *Server) handleChangeOwnPassword(w http.ResponseWriter, r *http.Request) {
	var body struct {
		OldPassword string `json:"old_password"`
		Password    string `json:"password"`
	}
	if !s.decodeUserBody(w, r, &body) {
		return
	}
	me := s.currentUser(r)
	if !s.checkPassword(w, r, me, body.OldPassword) {
		return
	}
	if !s.updateUsers(w, func(u *auth.Users) error { return u.SetPassword(me, body.Password) }) {
		return
	}
	u, ok := s.auth.users.user(me)
	if !ok {
		http.Error(w, "user disappeared while changing the password", http.StatusInternalServerError)
		return
	}
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.auth.sessions.Delete(c.Value)
	}
	s.startSession(w, me, u.Hash, time.Now())
	w.WriteHeader(http.StatusNoContent)
}
