package main

import (
	"flag"
	"fmt"
	"path/filepath"

	"dockerhv/internal/vm"
)

// runBackupFolder sets this machine's backup folder in config.json. A
// desktop app that manages this host as a remote one runs it over SSH, so
// the folder lives in one place: here, where scheduled backups read it.
// The folder was already checked by the caller (write, read, delete as the
// backup helper).
func runBackupFolder(args []string) error {
	fs := flag.NewFlagSet("backup-folder", flag.ContinueOnError)
	configPath := fs.String("config", filepath.Join(filepath.Dir(defaultVMsDir()), "config.json"), "path to config.json")
	onRoot := fs.Bool("on-root", false, "the folder is on the system disk")
	sameAsDisks := fs.Bool("same-as-disks", false, "the folder is on the same disk as the VM disks")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: dockerhv backup-folder [--config FILE] [--on-root] [--same-as-disks] FOLDER")
	}
	dir := fs.Arg(0)
	if err := vm.ValidateBackupDir(dir); err != nil {
		return err
	}
	return vm.SetBackupFolder(*configPath, "", vm.LocalNodeName, dir, *onRoot, *sameAsDisks)
}
