package main

import (
	"flag"
	"fmt"
	"path/filepath"

	"dockerhv/internal/vm"
)

// runStacksFolder sets this machine's Stacks folder in config.json. A
// desktop app that manages this host as a remote one runs it over SSH, so
// the folder lives in one place: here, where this host's own dashboard
// reads it. The folder was already checked by the caller.
func runStacksFolder(args []string) error {
	fs := flag.NewFlagSet("stacks-folder", flag.ContinueOnError)
	configPath := fs.String("config", filepath.Join(filepath.Dir(defaultVMsDir()), "config.json"), "path to config.json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: dockerhv stacks-folder [--config FILE] FOLDER")
	}
	dir := fs.Arg(0)
	if err := vm.ValidateStacksDir(dir); err != nil {
		return err
	}
	return vm.SetStacksFolder(*configPath, "", vm.LocalNodeName, dir)
}
