package cli

import (
	"context"
	"errors"
	"fmt"

	"github.com/drobilica/tarlink/internal/app"
	"github.com/spf13/cobra"
)

func (r Runner) recoverCommand() *cobra.Command {
	return &cobra.Command{Use: "recover", Short: "Reconcile an interrupted activation", Args: noArgs("usage: tarlink recover"), RunE: func(c *cobra.Command, _ []string) error {
		service, ok := r.Service.(interface{ Recover(context.Context) error })
		if !ok {
			return errors.New("recovery unavailable")
		}
		if err := service.Recover(c.Context()); err != nil {
			return err
		}
		_, err := fmt.Fprintln(r.Stdout, "No pending activation remains.")
		return err
	}}
}

func (r Runner) storageCommand() *cobra.Command {
	return &cobra.Command{Use: "storage", Short: "Report logical sizes of managed files", Args: noArgs("usage: tarlink storage"), RunE: func(c *cobra.Command, _ []string) error {
		service, ok := r.Service.(interface {
			Storage(context.Context) (app.StorageReport, error)
		})
		if !ok {
			return errors.New("storage report unavailable")
		}
		v, err := service.Storage(c.Context())
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(r.Stdout, "Current packages  %d bytes\nRollback packages %d bytes\nShared runtimes   %d bytes\nRegistry          %d bytes\nArtifact cache    %d bytes\nTotal             %d bytes\n", v.Current, v.Previous, v.Runtimes, v.Registry, v.Artifacts, v.Current+v.Previous+v.Runtimes+v.Registry+v.Artifacts)
		return err
	}}
}

func (r Runner) cacheCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "cache", Short: "Manage cached artifacts"}
	var preview bool
	clean := &cobra.Command{Use: "clean", Short: "Remove cached artifact bytes, including offline copies", Args: noArgs("usage: tarlink cache clean [--dry-run]"), RunE: func(c *cobra.Command, _ []string) error {
		service, ok := r.Service.(interface {
			CleanCache(context.Context, bool) (int64, error)
		})
		if !ok {
			return errors.New("cache cleanup unavailable")
		}
		size, err := service.CleanCache(c.Context(), preview)
		if err != nil {
			return err
		}
		label := "Removed"
		if preview {
			label = "Would remove"
		}
		_, err = fmt.Fprintf(r.Stdout, "%s %d bytes of cached artifacts. Offline installs may require a local repository.\n", label, size)
		return err
	}}
	clean.Flags().BoolVar(&preview, "dry-run", false, "preview without deleting files")
	cmd.AddCommand(clean)
	return cmd
}

func (r Runner) checkLockCommand() *cobra.Command {
	return &cobra.Command{Use: "check [file]", Short: "Check local catalog and offline artifact readiness", Args: cobra.MaximumNArgs(1), RunE: func(c *cobra.Command, args []string) error {
		service, ok := r.Service.(interface {
			CheckLock(context.Context, string) ([]app.Readiness, error)
		})
		if !ok {
			return errors.New("lock readiness unavailable")
		}
		path := "tarlink.lock"
		if len(args) > 0 {
			path = args[0]
		}
		result, err := service.CheckLock(c.Context(), path)
		if err != nil {
			return err
		}
		ready := 0
		for _, v := range result {
			detail := v.Problem
			if detail == "" {
				detail = "ready"
				ready++
			}
			if _, err := fmt.Fprintf(r.Stdout, "%s: %s\n", v.ID, detail); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintf(r.Stdout, "Offline resources ready for %d of %d applications.\n", ready, len(result)); err != nil {
			return err
		}
		if ready != len(result) {
			return errors.New("offline resources incomplete")
		}
		return nil
	}}
}

func (r Runner) runtimeCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "runtime", Short: "Inspect or repair referenced shared runtimes"}
	for _, action := range []string{"list", "verify"} {
		cmd.AddCommand(&cobra.Command{Use: action, Short: map[string]string{"list": "List runtime references", "verify": "Verify shared runtime baselines"}[action], Args: noArgs("usage: tarlink runtime " + action), RunE: func(c *cobra.Command, _ []string) error {
			service, ok := r.Service.(app.RuntimeService)
			if !ok {
				return errors.New("runtime service unavailable")
			}
			report, err := service.Runtimes(c.Context(), action == "verify")
			if err != nil {
				return err
			}
			for _, v := range report.Payloads {
				if _, err := fmt.Fprintf(r.Stdout, "%s %s %s: %s\n", v.App, v.Version, v.Status, v.Detail); err != nil {
					return err
				}
			}
			if report.Issues > 0 {
				return &app.Error{Code: app.CodeStateCorrupt, Op: "runtime verify", Err: errors.New("shared runtime verification failed")}
			}
			return nil
		}})
	}
	var previous bool
	repair := &cobra.Command{Use: "repair <app>", Short: "Replace the exact shared runtime used by an official application", Args: exactArgs(1, "usage: tarlink runtime repair <app>"), RunE: func(c *cobra.Command, args []string) error {
		service, ok := r.Service.(app.RuntimeService)
		if !ok {
			return errors.New("runtime service unavailable")
		}
		if err := service.RepairRuntime(c.Context(), args[0], previous); err != nil {
			return err
		}
		_, err := fmt.Fprintln(r.Stdout, "Repaired shared runtime for", args[0])
		return err
	}}
	repair.Flags().BoolVar(&previous, "previous", false, "repair the runtime retained for rollback")
	cmd.AddCommand(repair)
	return cmd
}
