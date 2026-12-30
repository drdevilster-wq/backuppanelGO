// Command backup-panel manages file backups on the Proxmox Backup Server host.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"github.com/drdevilster-wq/backuppanelGO/internal/disks"
	"github.com/drdevilster-wq/backuppanelGO/internal/jobs"
	"github.com/drdevilster-wq/backuppanelGO/internal/smbsource"
	"github.com/drdevilster-wq/backuppanelGO/internal/web"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "backup-panel:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 1 && args[0] == "disks" {
		return listDisks()
	}
	if len(args) > 1 || len(args) == 1 && args[0] != "init" {
		return errors.New("usage: backup-panel [init|disks]")
	}
	dir, err := config.ExecutableDir()
	if err != nil {
		return err
	}
	if len(args) == 1 {
		if _, err = config.Create(dir); err != nil {
			return fmt.Errorf("init config.json in %s: %w", dir, err)
		}
		fmt.Println("Created config.json in", dir)
		return nil
	}
	store, err := config.Open(dir)
	if err != nil {
		return fmt.Errorf("load config.json in %s: %w", dir, err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Cleanup logs individual warnings and scan failures. Independent jobs remain available.
	_ = smbsource.CleanupStale(ctx)
	if ctx.Err() != nil {
		return nil
	}
	return web.Run(ctx, jobs.New(store), dir)
}

func listDisks() error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	result, err := disks.List(ctx)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(result)
}
