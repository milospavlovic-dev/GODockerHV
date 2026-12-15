package auth

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unicode/utf8"
)

// AuditEntry is one line of audit.log: who did what, from where, and
// whether it worked.
type AuditEntry struct {
	Time   time.Time `json:"time"`
	User   string    `json:"user"`
	IP     string    `json:"ip"`
	Action string    `json:"action"`
	Target string    `json:"target,omitempty"`
	Detail string    `json:"detail,omitempty"`
	Node   string    `json:"node,omitempty"`
	OK     bool      `json:"ok"`
	Error  string    `json:"error,omitempty"`
}

// AuditMaxSize is where audit.log is rotated to audit.log.1 (replacing
// the previous one), so the two files together never pass twice this.
const AuditMaxSize = 5 << 20

func AuditPath(configPath string) string {
	return filepath.Join(filepath.Dir(configPath), "audit.log")
}

// AuditLog appends to audit.log. Only the service process writes it, so
// a mutex is enough.
type AuditLog struct {
	path    string
	maxSize int64
	mu      sync.Mutex
}

func NewAuditLog(path string) *AuditLog {
	return &AuditLog{path: path, maxSize: AuditMaxSize}
}

// auditFieldMax caps each text field of an entry: some come straight
// from requests (a VM name in the path, a user name typed at the login),
// and long ones would rotate the history out of the log or make a line
// too long to read back.
const auditFieldMax = 512

func capField(s string) string {
	if len(s) <= auditFieldMax {
		return s
	}
	s = s[:auditFieldMax]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s + "…"
}

func (a *AuditLog) Record(e AuditEntry) error {
	for _, f := range []*string{&e.User, &e.IP, &e.Action, &e.Target, &e.Detail, &e.Node, &e.Error} {
		*f = capField(*f)
	}
	line, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("encoding audit entry: %w", err)
	}
	line = append(line, '\n')
	a.mu.Lock()
	defer a.mu.Unlock()
	if st, err := os.Stat(a.path); err == nil && st.Size()+int64(len(line)) > a.maxSize {
		if err := os.Rename(a.path, a.path+".1"); err != nil {
			return fmt.Errorf("rotating %s: %w", a.path, err)
		}
	}
	f, err := os.OpenFile(a.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("opening %s: %w", a.path, err)
	}
	if _, err := f.Write(line); err != nil {
		f.Close()
		return fmt.Errorf("writing %s: %w", a.path, err)
	}
	return f.Close()
}

// Recent returns up to n entries, newest first, from audit.log and the
// rotated audit.log.1. Lines that don't parse are skipped.
func (a *AuditLog) Recent(n int) ([]AuditEntry, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var all []AuditEntry
	for _, p := range []string{a.path + ".1", a.path} {
		entries, err := readAudit(p)
		if err != nil {
			return nil, err
		}
		all = append(all, entries...)
	}
	if len(all) > n {
		all = all[len(all)-n:]
	}
	out := make([]AuditEntry, len(all))
	for i, e := range all {
		out[len(all)-1-i] = e
	}
	return out, nil
}

func readAudit(path string) ([]AuditEntry, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	defer f.Close()
	var out []AuditEntry
	br := bufio.NewReaderSize(f, 64<<10)
	for {
		line, err := br.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			// A line longer than any entry Record writes: skip it whole
			// instead of failing the read of every other entry.
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = br.ReadSlice('\n')
			}
			if err != nil && !errors.Is(err, io.EOF) {
				return nil, fmt.Errorf("reading %s: %w", path, err)
			}
			continue
		}
		var e AuditEntry
		if len(line) > 0 && json.Unmarshal(line, &e) == nil {
			out = append(out, e)
		}
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", path, err)
		}
	}
}
