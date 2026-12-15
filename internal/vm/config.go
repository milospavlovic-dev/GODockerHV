// Package vm owns wizard-facing concerns: app-level config (disks/ISO
// folders), free-port suggestion, and turning a wizard submission into a
// running VM container.
package vm

import (
	"encoding/json"
	"os"
)

type Config struct {
	DisksRoot string `json:"disks_root"`
	ISORepo   string `json:"iso_repo"`
	// BackupDir is never blanked when missing, unlike the two above: a
	// share that isn't mounted must be reported, not forgotten.
	BackupDir         string          `json:"backup_dir,omitempty"`
	BackupOnRoot      bool            `json:"backup_on_root,omitempty"` // BackupDir was on the system disk when it was set
	BackupSameAsDisks bool            `json:"backup_same_as_disks,omitempty"`
	BackupSchedule    *BackupSchedule `json:"backup_schedule,omitempty"` // read by this host's backup helper
	StacksDir         string          `json:"stacks_dir,omitempty"`      // compose stacks: one subfolder each
	Networks          []Network       `json:"-"`                         // loaded from the sibling networks.json, not part of config.json itself
}

// LoadConfig reads config.json, re-validating that both folders still exist
// (mirrors load_config()'s behavior — the app folder may have moved to a
// different machine since it was last configured). Missing/invalid paths
// are silently blanked, not an error, matching the bash app's forgiving
// re-prompt-on-next-wizard-run behavior.
func LoadConfig(path string) Config {
	var cfg Config
	if data, err := os.ReadFile(path); err == nil {
		json.Unmarshal(data, &cfg)
	}
	if cfg.DisksRoot != "" {
		if info, err := os.Stat(cfg.DisksRoot); err != nil || !info.IsDir() {
			cfg.DisksRoot = ""
		}
	}
	if cfg.ISORepo != "" {
		if info, err := os.Stat(cfg.ISORepo); err != nil || !info.IsDir() {
			cfg.ISORepo = ""
		}
	}
	cfg.Networks = LoadNetworks(NetworksPath(path))
	return cfg
}

// rawConfig reads config.json as it is, for a change to one setting that
// must keep the others even when LoadConfig would blank them.
func rawConfig(path string) Config {
	var cfg Config
	if data, err := os.ReadFile(path); err == nil {
		json.Unmarshal(data, &cfg)
	}
	return cfg
}

func SaveConfig(path string, cfg Config) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}
