package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"dockerhv/internal/backupsched"
	"dockerhv/internal/docker"
	"dockerhv/internal/vm"
)

// runBackupHelper is the entrypoint of the godockerhv-backup container (see
// docker.EnsureBackupHelper).
func runBackupHelper(args []string) {
	log.SetPrefix("backup ")
	backupsched.UseHostZone(docker.BackupHostRoot)
	fs := flag.NewFlagSet("backup", flag.ExitOnError)
	configPath := fs.String("config", "", "host path of config.json")
	fs.Parse(args)
	if !filepath.IsAbs(*configPath) {
		log.Fatalf("--config must be the absolute host path of config.json, got %q", *configPath)
	}
	cli, err := docker.NewClient()
	if err != nil {
		log.Fatalf("creating Docker client: %v", err)
	}
	log.Printf("GODockerHV backup %s starting, config %s", appVersion(), *configPath)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if err := backupsched.Run(ctx, cli, *configPath, docker.BackupHostRoot, "/state", appVersion()); err != nil {
		log.Fatal(err)
	}
}

// runBackupSchedule sets this machine's backup schedule in config.json; a
// desktop app managing this host runs it over SSH (see runBackupFolder).
func runBackupSchedule(args []string) error {
	fs := flag.NewFlagSet("backup-schedule", flag.ContinueOnError)
	configPath := fs.String("config", filepath.Join(filepath.Dir(defaultVMsDir()), "config.json"), "path to config.json")
	at := fs.String("time", "", "HH:MM, the host's clock")
	days := fs.String("days", "", "weekdays, 0 = Sunday, e.g. 1,2,3,4,5")
	off := fs.Bool("off", false, "no scheduled backups")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *off {
		return vm.SetBackupSchedule(*configPath, "", vm.LocalNodeName, nil)
	}
	if *at == "" || *days == "" || fs.NArg() != 0 {
		return fmt.Errorf("usage: dockerhv backup-schedule [--config FILE] (--time HH:MM --days 1,2,3 | --off)")
	}
	d, err := vm.ParseBackupDays(*days)
	if err != nil {
		return err
	}
	return vm.SetBackupSchedule(*configPath, "", vm.LocalNodeName, &vm.BackupSchedule{Time: *at, Days: d})
}
