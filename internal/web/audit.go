package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"path"
	"strings"
	"time"
	"unicode"

	"dockerhv/internal/auth"
)

// auditedReads are reads that hand out credentials, so who took them is
// recorded too.
var auditedReads = map[string]bool{
	"GET /api/clusters/{name}/kubeconfig": true,
	"GET /api/vms/{name}/vnc-password":    true,
}

// auditActions names every route that changes something, by its pattern.
// A route missing here still gets audited, under its method and path.
var auditActions = map[string]string{
	"POST /api/image/build":                         "Build image",
	"POST /api/clean":                               "Clean up",
	"POST /api/vms/{name}/recreate":                 "Recreate VM",
	"POST /api/vms/{name}/start":                    "Start VM",
	"POST /api/vms/{name}/stop":                     "Stop VM",
	"POST /api/vms/{name}/autostart":                "Set autostart",
	"POST /api/autostart":                           "Save autostart order",
	"DELETE /api/vms/{name}":                        "Delete VM",
	"POST /api/vms/{name}/modify":                   "Modify VM",
	"POST /api/vms/{name}/network":                  "Change VM network",
	"POST /api/networks":                            "Create network",
	"DELETE /api/networks/{name}":                   "Delete network",
	"PUT /api/shared-addresses/{ip}":                "Set shared address",
	"DELETE /api/shared-addresses/{ip}":             "Remove shared address",
	"POST /api/nodes":                               "Add host",
	"POST /api/nodes/{name}":                        "Change host",
	"DELETE /api/nodes/{name}":                      "Remove host",
	"POST /api/nodes/{name}/test":                   "Test host",
	"POST /api/vms/{name}/snapshots":                "Create snapshot",
	"POST /api/vms/{name}/snapshots/{snap}/restore": "Restore snapshot",
	"DELETE /api/vms/{name}/snapshots/{snap}":       "Delete snapshot",
	"POST /api/config":                              "Save settings",
	"POST /api/vms":                                 "Create VM",
	"POST /api/cloud-images/{name}/download":        "Download cloud image",
	"POST /api/clusters":                            "Create cluster",
	"DELETE /api/clusters/{name}":                   "Delete cluster",
	"POST /api/clusters/{name}/start":               "Start cluster",
	"POST /api/clusters/{name}/stop":                "Stop cluster",
	"POST /api/clusters/{name}/autostart":           "Cluster start with host",
	"POST /api/clusters/{name}/nodes":               "Add cluster node",
	"DELETE /api/clusters/{name}/nodes/{vm}":        "Remove cluster node",
	"POST /api/clusters/{name}/upgrade":             "Upgrade k3s",
	"GET /api/clusters/{name}/kubeconfig":           "Download kubeconfig",
	"GET /api/vms/{name}/vnc-password":              "Read VNC password",
	"POST /api/vms/{name}/backups":                  "Back up VM",
	"POST /api/vms/{name}/backups/{backup}/restore": "Restore backup",
	"POST /api/restore":                             "Restore to host",
	"DELETE /api/vms/{name}/backups/{backup}":       "Delete backup",
	"DELETE /api/restore":                           "Delete backup",
	"POST /api/backup-folder":                       "Set backup folder",
	"POST /api/backup-schedule":                     "Set backup schedule",
	"POST /api/vms/{name}/backup-settings":          "Set VM backup settings",
	"POST /api/containers/{name}/start":             "Start container",
	"POST /api/containers/{name}/stop":              "Stop container",
	"POST /api/containers/{name}/restart":           "Restart container",
	"POST /api/vms/{name}/stacks":                   "Set VM's stacks",
	"POST /api/stacks/{name}/start":                 "Start stack",
	"POST /api/stacks/{name}/stop":                  "Stop stack",
	"POST /api/stacks/{name}/restart":               "Restart stack",
	"POST /api/stacks-folder":                       "Set stacks folder",
	"POST /api/compose":                             "Create stack",
	"POST /api/compose/{name}/file":                 "Edit stack",
	"DELETE /api/compose/{name}":                    "Delete stack",
	"POST /api/compose/{name}/start":                "Start stack",
	"POST /api/compose/{name}/stop":                 "Stop stack",
	"POST /api/compose/{name}/restart":              "Restart stack",
	"POST /api/compose/{name}/update":               "Update stack",
	"POST /api/compose/{name}/rollback":             "Roll back stack",
	"POST /api/compose/{name}/deploy":               "Deploy stack",
	"POST /api/compose/{name}/down":                 "Take stack down",
	"POST /api/users":                               "Add user",
	"POST /api/users/{name}/role":                   "Change user role",
	"POST /api/users/{name}/password":               "Reset user password",
	"DELETE /api/users/{name}":                      "Delete user",
	"POST /api/me/password":                         "Change own password",
}

const (
	auditBodyPeek = 64 << 10
	auditErrorMax = 300
	auditShowMax  = 2000
)

func auditAction(r *http.Request) string {
	if a := auditActions[r.Pattern]; a != "" {
		return a
	}
	return r.Method + " " + r.URL.Path
}

// auditRecorder keeps the status and, on failure, the start of the error
// text the handler wrote.
type auditRecorder struct {
	http.ResponseWriter
	status int
	errBuf bytes.Buffer
}

func (a *auditRecorder) WriteHeader(code int) {
	a.status = code
	a.ResponseWriter.WriteHeader(code)
}

func (a *auditRecorder) Write(b []byte) (int, error) {
	if a.status == 0 {
		a.status = http.StatusOK
	}
	if a.status >= 400 && a.errBuf.Len() < auditErrorMax {
		a.errBuf.Write(b[:min(len(b), auditErrorMax-a.errBuf.Len())])
	}
	return a.ResponseWriter.Write(b)
}

func (a *auditRecorder) Unwrap() http.ResponseWriter { return a.ResponseWriter }

// audited runs h and records what it did. Only a few named fields of the
// body are kept (never the rest: host passwords and settings travel there).
func (s *Server) audited(w http.ResponseWriter, r *http.Request, user string, h http.HandlerFunc) {
	e := auth.AuditEntry{
		Time:   time.Now(),
		User:   user,
		IP:     clientIP(r),
		Action: auditAction(r),
		Target: r.PathValue("name"),
		Node:   r.URL.Query().Get("node"),
	}
	var body struct {
		Name    string `json:"name"`
		Node    string `json:"node"`
		Network string `json:"network"`
		Enabled *bool  `json:"enabled"`
		As      string `json:"as"`
		Dir     string `json:"dir"`
		Path    string `json:"path"`
		Backup  string `json:"backup"`
		Role    string `json:"role"`
		Version string `json:"version"`
		Host    string `json:"host"`
	}
	if r.Body != nil {
		data, _ := io.ReadAll(io.LimitReader(r.Body, auditBodyPeek))
		r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(data), r.Body))
		json.Unmarshal(data, &body)
	}
	if e.Target == "" {
		e.Target = body.Name
	}
	if e.Target == "" {
		e.Target = body.As
	}
	if e.Node == "" {
		e.Node = body.Node
	}
	if r.Pattern == "DELETE /api/restore" {
		q := r.URL.Query()
		body.Backup, body.Dir, body.Path = q.Get("backup"), q.Get("dir"), q.Get("path")
	}
	var detail []string
	if ip := r.PathValue("ip"); ip != "" {
		e.Target = ip
		if body.Name != "" {
			detail = append(detail, "name "+body.Name)
		}
	}
	if snap := r.PathValue("snap"); snap != "" {
		detail = append(detail, "snapshot "+snap)
	}
	if b := r.PathValue("backup"); b != "" {
		detail = append(detail, "backup "+b)
	}
	if body.Backup != "" {
		d := "backup " + body.Backup
		if dir := path.Join(body.Dir, body.Path); dir != "" {
			d += " in " + dir
		}
		detail = append(detail, d)
	}
	if r.URL.Query().Get("force") == "true" {
		detail = append(detail, "force")
	}
	if body.Network != "" {
		detail = append(detail, "network "+body.Network)
	}
	if body.Role != "" {
		detail = append(detail, "role "+body.Role)
	}
	if v := r.PathValue("vm"); v != "" {
		detail = append(detail, "node "+v)
	}
	if body.Host != "" {
		detail = append(detail, "on "+body.Host)
	}
	if body.Version != "" {
		detail = append(detail, "version "+body.Version)
	}
	if body.Enabled != nil {
		detail = append(detail, map[bool]string{true: "on", false: "off"}[*body.Enabled])
	}
	e.Detail = strings.Join(detail, ", ")

	rec := &auditRecorder{ResponseWriter: w}
	h(rec, r)
	e.OK = rec.status < 400
	if !e.OK {
		e.Error = strings.TrimSpace(rec.errBuf.String())
	}
	s.recordAudit(e)
}

// recordAudit writes e to audit.log and, as before, a line to the journal.
func (s *Server) recordAudit(e auth.AuditEntry) {
	what := e.Action
	for _, part := range []string{e.Target, e.Detail} {
		if part != "" {
			what += " " + part
		}
	}
	if e.Node != "" {
		what += " on " + e.Node
	}
	result := "ok"
	if !e.OK {
		result = "failed: " + e.Error
	}
	// User, target and detail come from the request: a newline in them
	// would forge a whole journal line of its own (audit.log is JSON, safe).
	log.Print(noControlChars(fmt.Sprintf("audit: %s (%s) %s: %s", e.User, e.IP, what, result)))
	if err := s.auth.audit.Record(e); err != nil {
		log.Printf("audit log: %v", err)
	}
}

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) {
	if s.auth == nil {
		http.Error(w, "the audit log exists only in service mode", http.StatusNotFound)
		return
	}
	entries, err := s.auth.audit.Recent(auditShowMax)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if entries == nil {
		entries = []auth.AuditEntry{}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(entries)
}

func noControlChars(s string) string {
	return strings.Map(func(r rune) rune {
		// U+2028/U+2029 aren't control characters, but some log viewers
		// start a new line on them.
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return '?'
		}
		return r
	}, s)
}
