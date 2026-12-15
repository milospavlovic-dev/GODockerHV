package auth

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestUsersAddVerifyAndFileIsPrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.json")
	u, err := LoadUsers(path)
	if err != nil {
		t.Fatalf("LoadUsers: %v", err)
	}
	if err := u.Add("ana", RoleAdmin, "correct horse"); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := u.Add("ana", RoleOperator, "another pass"); err == nil {
		t.Errorf("adding an existing user succeeded")
	}
	if err := u.Add("bob", RoleOperator, "short"); err == nil {
		t.Errorf("a password under %d characters was accepted", MinPasswordLen)
	}

	reloaded, err := LoadUsers(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if u, ok := reloaded.Verify("ana", "correct horse"); !ok || u.Role != RoleAdmin {
		t.Errorf("Verify(right password) = %q, %v", u.Role, ok)
	}
	if _, ok := reloaded.Verify("ana", "wrong horse"); ok {
		t.Errorf("Verify accepted a wrong password")
	}
	if _, ok := reloaded.Verify("nobody", "correct horse"); ok {
		t.Errorf("Verify accepted an unknown user")
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("users.json mode = %o, want 600", st.Mode().Perm())
	}
}

func TestUsersRefuseDeletingTheLastAdmin(t *testing.T) {
	u, _ := LoadUsers(filepath.Join(t.TempDir(), "users.json"))
	if err := u.Add("ana", RoleAdmin, "password1"); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := u.Add("op", RoleOperator, "password2"); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := u.Delete("ana"); err == nil {
		t.Errorf("deleting the last admin succeeded")
	}
	if err := u.Delete("op"); err != nil {
		t.Errorf("deleting an operator: %v", err)
	}
}

func TestRoleAllows(t *testing.T) {
	if !RoleAdmin.Allows(RoleOperator) || !RoleAdmin.Allows(RoleAdmin) {
		t.Errorf("admin must be allowed everything")
	}
	if !RoleOperator.Allows(RoleOperator) || RoleOperator.Allows(RoleAdmin) {
		t.Errorf("operator must be allowed operator routes only")
	}
	if Role("").Allows(RoleOperator) {
		t.Errorf("no role must be allowed nothing")
	}
}

func TestSessionsExpireOnIdleAndMaxAgeButNotOnPolling(t *testing.T) {
	s := NewSessions()
	t0 := time.Now()
	tok := s.New("ana", "", t0)

	// Polling for longer than SessionIdle doesn't keep the session alive.
	if _, ok := s.Get(tok, t0.Add(SessionIdle-time.Minute), false); !ok {
		t.Fatalf("session gone before SessionIdle")
	}
	if _, ok := s.Get(tok, t0.Add(SessionIdle+time.Minute), false); ok {
		t.Errorf("polling alone kept the session alive past SessionIdle")
	}

	// Activity keeps it alive, but only up to SessionMaxAge.
	tok = s.New("ana", "", t0)
	for at := time.Duration(0); at < SessionMaxAge; at += SessionIdle / 2 {
		if _, ok := s.Get(tok, t0.Add(at), true); !ok {
			t.Fatalf("active session expired at %s", at)
		}
	}
	if _, ok := s.Get(tok, t0.Add(SessionMaxAge+time.Minute), true); ok {
		t.Errorf("session outlived SessionMaxAge")
	}

	tok = s.New("ana", "", t0)
	s.Delete(tok)
	if _, ok := s.Get(tok, t0, true); ok {
		t.Errorf("deleted session still valid")
	}
}

func TestThrottleBacksOffAfterFreeAttempts(t *testing.T) {
	th := NewThrottle()
	now := time.Now()
	for i := 0; i < freeAttempts-1; i++ {
		th.Fail("k", now)
	}
	if w := th.Wait("k", now); w != 0 {
		t.Errorf("waiting %s before the free attempts are used up", w)
	}
	th.Fail("k", now)
	if w := th.Wait("k", now); w != time.Second {
		t.Errorf("first lockout = %s, want 1s", w)
	}
	th.Fail("k", now)
	if w := th.Wait("k", now); w != 2*time.Second {
		t.Errorf("second lockout = %s, want 2s", w)
	}
	for i := 0; i < 30; i++ {
		th.Fail("k", now)
	}
	if w := th.Wait("k", now); w != maxLockout {
		t.Errorf("lockout = %s, want capped at %s", w, maxLockout)
	}
	th.Succeed("k")
	if w := th.Wait("k", now); w != 0 {
		t.Errorf("still waiting %s after a success", w)
	}
}

func TestSelfSignedCertificateLoads(t *testing.T) {
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "tls", "cert.pem"), filepath.Join(dir, "tls", "key.pem")
	created, err := EnsureSelfSigned(cert, key)
	if err != nil || !created {
		t.Fatalf("EnsureSelfSigned = %v, %v", created, err)
	}
	if created, err := EnsureSelfSigned(cert, key); err != nil || created {
		t.Errorf("second EnsureSelfSigned = %v, %v; want existing pair kept", created, err)
	}
	if _, fp, err := LoadTLS(cert, key); err != nil || len(fp) != 95 {
		t.Errorf("LoadTLS fingerprint %q, err %v", fp, err)
	}
	st, err := os.Stat(key)
	if err != nil {
		t.Fatalf("stat key: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("key mode = %o, want 600", st.Mode().Perm())
	}
}

func TestThrottleForgetsOldKeysOnlyWhenFull(t *testing.T) {
	th := NewThrottle()
	start := time.Unix(1_000_000, 0)
	for i := 0; i < freeAttempts+1; i++ {
		th.Fail("user:ana", start)
	}
	later := start.Add(forgetAfter + time.Minute)
	th.Fail("ip:other", later)
	if _, ok := th.m["user:ana"]; !ok {
		t.Errorf("a key was forgotten while the map was small")
	}
	for i := 0; i < sweepAbove; i++ {
		th.Fail(fmt.Sprintf("ip:%d", i), later)
	}
	if _, ok := th.m["user:ana"]; ok {
		t.Errorf("a key idle for over %s was kept in a full map", forgetAfter)
	}
	if _, ok := th.m["ip:other"]; !ok {
		t.Errorf("a recent key was forgotten")
	}
}

func TestSetRoleRefusesDemotingTheLastAdmin(t *testing.T) {
	u, _ := LoadUsers(filepath.Join(t.TempDir(), "users.json"))
	if err := u.Add("ana", RoleAdmin, "password1"); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := u.Add("op", RoleOperator, "password2"); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := u.SetRole("ana", RoleOperator); err == nil {
		t.Errorf("demoting the last admin succeeded")
	}
	if err := u.SetRole("op", RoleAdmin); err != nil {
		t.Fatalf("promoting op: %v", err)
	}
	if err := u.SetRole("ana", RoleOperator); err != nil {
		t.Errorf("demoting ana with another admin present: %v", err)
	}
}

func TestUpdateWorksOnTheFileNotAStaleCopy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.json")
	if err := Update(path, func(u *Users) error { return u.Add("ana", RoleAdmin, "password1") }); err != nil {
		t.Fatalf("Update ana: %v", err)
	}
	stale, _ := LoadUsers(path)
	if err := Update(path, func(u *Users) error { return u.Add("bob", RoleOperator, "password2") }); err != nil {
		t.Fatalf("Update bob: %v", err)
	}
	if err := Update(path, func(u *Users) error { return u.SetRole("bob", RoleAdmin) }); err != nil {
		t.Fatalf("Update bob role: %v", err)
	}
	u, _ := LoadUsers(path)
	if got := u.List(); len(got) != 2 || got[1].Role != RoleAdmin {
		t.Errorf("users after updates = %+v, want ana and admin bob", got)
	}
	if len(stale.List()) != 1 {
		t.Errorf("an instance loaded earlier changed under us")
	}
}

func TestThrottleTryLetsOnlyTheFreeAttemptsOfABurstThrough(t *testing.T) {
	th := NewThrottle()
	now := time.Now()
	var passed atomic.Int32
	var wg sync.WaitGroup
	for range 100 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if th.Try([]string{"ip:1.2.3.4", "user:ana"}, now) == 0 {
				passed.Add(1)
			}
		}()
	}
	wg.Wait()
	if n := passed.Load(); n != freeAttempts {
		t.Errorf("%d of 100 parallel attempts were let through, want %d", n, freeAttempts)
	}
}

func TestThrottleUntryKeepsEarlierFailures(t *testing.T) {
	th := NewThrottle()
	now := time.Now()
	for range freeAttempts + 2 {
		th.Fail("ip:1.2.3.4", now)
	}
	if th.Wait("ip:1.2.3.4", now) == 0 {
		t.Fatalf("the key is not slowed down after %d failures", freeAttempts+2)
	}
	th.Untry([]string{"ip:1.2.3.4"})
	if th.Wait("ip:1.2.3.4", now) == 0 {
		t.Errorf("taking back one attempt wiped the key's earlier failures")
	}
}

func TestThrottleUntryLeavesNoLockoutForTheAttemptItTakesBack(t *testing.T) {
	th := NewThrottle()
	now := time.Now()
	for range freeAttempts + 1 {
		th.Fail("ip:1.2.3.4", now)
	}
	later := now.Add(time.Hour) // the earlier lockout has run out
	if w := th.Try([]string{"ip:1.2.3.4"}, later); w != 0 {
		t.Fatalf("Try waits %v after the lockout ran out", w)
	}
	th.Untry([]string{"ip:1.2.3.4"})
	if w := th.Wait("ip:1.2.3.4", later); w != 0 {
		t.Errorf("an attempt that was taken back still locks the key for %v", w)
	}
}
