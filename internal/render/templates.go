// Package render turns wizard input into a VM's start.sh, using the exact
// QEMU flags from the bash app's templates/*.start.tpl — only the ${VAR}
// substitution and string-splicing mechanism changed (to Go text/template),
// never the QEMU invocations themselves.
package render

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io"
	"text/template"
)

//go:embed assets/*.tpl
var assetsFS embed.FS

var templates = template.Must(template.ParseFS(assetsFS, "assets/*.tpl"))

type ExtraDisk struct {
	Index int
	Size  string
}

type ISODrive struct {
	Index int
	File  string
}

// Data is the full set of wizard inputs needed to render either per-OS
// start.sh template.
type Data struct {
	VMName        string
	DiskSize      string
	CPUCount      int
	Cores         int
	Threads       int
	RAMMB         int
	ExtraDisks    []ExtraDisk
	ISOFiles      []ISODrive
	PeerMcastAddr string // non-empty enables a second NIC (-netdev socket,mcast=...) for VM-to-VM reachability
	PeerMcastPort int
	PeerMAC       string // unique per VM — without it every VM's peer NIC shares QEMU's default MAC
	UUID          string // machine -uuid, generated once and persisted — without it Windows sees a fresh hardware UUID on every container start
	LANEnabled    bool   // enables a tap NIC bridged to the container's macvlan interface, for direct physical-LAN visibility
	LocalIPMAC    string // non-empty enables a tap NIC bridged to the container's routed-network veth (found by this MAC), for a static address in a host network
	CloudSeed     bool   // attaches lin_data/seed read-only as cloud-init's NoCloud disk (label cidata)
	K8sAPI        bool   // forwards the guest's 6443 (a k8s server node's API)
}

var templateFiles = map[string]string{
	"Linux":   "linux.start.tpl",
	"Windows": "windows.start.tpl",
}

// TemplateHash identifies the version of an OS's start.sh template, so a
// container created from an older one can be told apart; "" for an
// unknown OS.
func TemplateHash(osType string) string {
	data, err := assetsFS.ReadFile("assets/" + templateFiles[osType])
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:6])
}

// StartScript renders the given OS's start.sh template ("Linux" or
// "Windows") to w.
func StartScript(w io.Writer, osType string, data Data) error {
	return templates.ExecuteTemplate(w, templateFiles[osType], data)
}
