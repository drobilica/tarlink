package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/drobilica/tarlink/internal/app"
	"github.com/drobilica/tarlink/internal/artifactrepo"
	"github.com/spf13/cobra"
)

func (r Runner) repositoryCommand() *cobra.Command {
	command := &cobra.Command{Use: "repository", Short: "Manage static artifact repositories"}
	command.AddCommand(r.repositoryInitCommand(), r.repositorySyncCommand(), r.repositoryVerifyCommand(), r.repositoryStatusCommand(), r.repositoryAddCommand(), r.repositoryRemoveCommand(), r.repositoryListCommand())
	return command
}

type repositoryOperations interface {
	RepositoryInit(string) error
	RepositoryVerify(context.Context, string) (app.RepositoryReport, error)
	RepositorySync(context.Context, string, artifactrepo.Selection, bool) (app.RepositoryReport, error)
	RepositoryStatus(context.Context, string, artifactrepo.Selection) (app.RepositoryReport, error)
}

func repositoryScopeLabel(selection artifactrepo.Selection) (string, string) {
	scope := selection.App
	if scope == "" {
		scope = "all"
	}
	platform := selection.Platform
	if platform == "" {
		platform = "all"
	}
	return scope, platform
}

func (r Runner) repositoryInitCommand() *cobra.Command {
	usage := "usage: tarlink repository init PATH"
	command := &cobra.Command{Use: "init PATH", Short: "Initialize an artifact repository", Args: exactArgs(1, usage), RunE: func(_ *cobra.Command, args []string) error {
		service, err := r.requireService()
		if err != nil {
			return err
		}
		ops, ok := service.(repositoryOperations)
		if !ok {
			return errors.New("repository management is unavailable")
		}
		return ops.RepositoryInit(args[0])
	}}
	configureCommand(command, usage)
	return command
}
func (r Runner) printRepositoryUnsupported(report app.RepositoryReport) error {
	if len(report.Unsupported) == 0 {
		return nil
	}
	_, err := fmt.Fprintln(r.Stdout, "unsupported="+strings.Join(report.Unsupported, ","))
	return err
}

func (r Runner) repositoryVerifyCommand() *cobra.Command {
	var jsonOutput bool
	usage := "usage: tarlink repository verify PATH [--json]"
	command := &cobra.Command{Use: "verify PATH", Short: "Verify repository metadata and artifact digests", Args: exactArgs(1, usage), RunE: func(cmd *cobra.Command, args []string) error {
		service, err := r.requireService()
		if err != nil {
			return err
		}
		ops, ok := service.(repositoryOperations)
		if !ok {
			return errors.New("repository management is unavailable")
		}
		report, err := ops.RepositoryVerify(cmd.Context(), args[0])
		if jsonOutput {
			if jsonErr := writeJSON(r.Stdout, report); jsonErr != nil && err == nil {
				err = jsonErr
			}
			return err
		}
		if err == nil {
			_, err = fmt.Fprintf(r.Stdout, "Verified %d objects. Registry approval is not implied.\n", len(report.Objects))
		}
		return err
	}}
	command.Flags().BoolVar(&jsonOutput, "json", false, "write JSON")
	configureCommand(command, usage)
	return command
}
func (r Runner) repositorySyncCommand() *cobra.Command {
	var appID, platform string
	var all, dry, jsonOutput bool
	usage := "usage: tarlink repository sync PATH [--app ID] [--platform PLATFORM] [--all-retained] [--dry-run] [--json]"
	command := &cobra.Command{Use: "sync PATH", Short: "Mirror approved artifacts additively", Args: exactArgs(1, usage), RunE: func(ctx *cobra.Command, args []string) error {
		service, err := r.requireService()
		if err != nil {
			return err
		}
		ops, ok := service.(repositoryOperations)
		if !ok {
			return errors.New("repository management is unavailable")
		}
		selection := artifactrepo.Selection{App: appID, Platform: platform, AllRetained: all}
		report, err := ops.RepositorySync(ctx.Context(), args[0], selection, dry)
		if jsonOutput {
			if jsonErr := writeJSON(r.Stdout, report); jsonErr != nil && err == nil {
				err = jsonErr
			}
			return err
		}
		if report.Revision != "" {
			scope, scopePlatform := repositoryScopeLabel(selection)
			if _, printErr := fmt.Fprintf(r.Stdout, "revision %s scope=%s platform=%s retention=%s: required=%d downloaded=%d repaired=%d unchanged=%d removed=0 retained=%d\n", report.Revision, scope, scopePlatform, report.Retention, report.Required, report.Downloaded, report.Repaired, report.Unchanged, report.Retained); err == nil {
				err = printErr
			}
			if unsupportedErr := r.printRepositoryUnsupported(report); err == nil {
				err = unsupportedErr
			}
		}
		return err
	}}
	command.Flags().StringVar(&appID, "app", "", "exact application ID")
	command.Flags().StringVar(&platform, "platform", "", "linux-amd64 or linux-arm64")
	command.Flags().BoolVar(&all, "all-retained", false, "include all retained releases (release-count bound pending history ordering)")
	command.Flags().BoolVar(&dry, "dry-run", false, "report without downloading or mutating")
	command.Flags().BoolVar(&jsonOutput, "json", false, "write JSON")
	configureCommand(command, usage)
	return command
}
func (r Runner) repositoryStatusCommand() *cobra.Command {
	var appID, platform string
	var all, jsonOutput bool
	usage := "usage: tarlink repository status PATH [--app ID] [--platform PLATFORM] [--all-retained] [--json]"
	command := &cobra.Command{Use: "status PATH", Short: "Show repository status", Args: exactArgs(1, usage), RunE: func(cmd *cobra.Command, args []string) error {
		service, err := r.requireService()
		if err != nil {
			return err
		}
		ops, ok := service.(repositoryOperations)
		if !ok {
			return errors.New("repository management is unavailable")
		}
		selection := artifactrepo.Selection{App: appID, Platform: platform, AllRetained: all}
		report, err := ops.RepositoryStatus(cmd.Context(), args[0], selection)
		if jsonOutput {
			if jsonErr := writeJSON(r.Stdout, report); jsonErr != nil && err == nil {
				err = jsonErr
			}
			return err
		}
		if report.Revision != "" {
			scope, scopePlatform := repositoryScopeLabel(selection)
			if _, printErr := fmt.Fprintf(r.Stdout, "revision %s scope=%s platform=%s retention=%s: required=%d unchanged=%d missing=%d corrupt=%d retained=%d\n", report.Revision, scope, scopePlatform, report.Retention, report.Required, report.Unchanged, report.Missing, report.Corrupt, report.Retained); err == nil {
				err = printErr
			}
			if unsupportedErr := r.printRepositoryUnsupported(report); err == nil {
				err = unsupportedErr
			}
		}
		return err
	}}
	command.Flags().StringVar(&appID, "app", "", "exact application ID")
	command.Flags().StringVar(&platform, "platform", "", "linux-amd64 or linux-arm64")
	command.Flags().BoolVar(&all, "all-retained", false, "include all retained releases (release-count bound pending history ordering)")
	command.Flags().BoolVar(&jsonOutput, "json", false, "write JSON")
	configureCommand(command, usage)
	return command
}

func (r Runner) repositoryAddCommand() *cobra.Command {
	usage := "usage: tarlink repository add URL_OR_PATH"
	command := &cobra.Command{Use: "add URL_OR_PATH", Short: "Add a repository source", Args: exactArgs(1, usage), RunE: func(_ *cobra.Command, args []string) error {
		service, err := r.requireService()
		if err != nil {
			return err
		}
		value, ok := service.(interface{ AddRepositorySource(string) error })
		if !ok {
			return errors.New("repository management is unavailable")
		}
		return value.AddRepositorySource(args[0])
	}}
	configureCommand(command, usage)
	return command
}

func (r Runner) repositoryRemoveCommand() *cobra.Command {
	usage := "usage: tarlink repository remove URL_OR_PATH"
	command := &cobra.Command{Use: "remove URL_OR_PATH", Short: "Remove a repository source", Args: exactArgs(1, usage), RunE: func(_ *cobra.Command, args []string) error {
		service, err := r.requireService()
		if err != nil {
			return err
		}
		value, ok := service.(interface{ RemoveRepositorySource(string) error })
		if !ok {
			return errors.New("repository management is unavailable")
		}
		return value.RemoveRepositorySource(args[0])
	}}
	configureCommand(command, usage)
	return command
}

func (r Runner) repositoryListCommand() *cobra.Command {
	usage := "usage: tarlink repository list"
	command := &cobra.Command{Use: "list", Short: "List repository sources", Args: noArgs(usage), RunE: func(_ *cobra.Command, _ []string) error {
		service, err := r.requireService()
		if err != nil {
			return err
		}
		value, ok := service.(interface{ RepositorySources() ([]string, error) })
		if !ok {
			return errors.New("repository management is unavailable")
		}
		sources, err := value.RepositorySources()
		if err != nil {
			return err
		}
		for _, source := range sources {
			if _, err := fmt.Fprintln(r.Stdout, source); err != nil {
				return err
			}
		}
		return nil
	}}
	configureCommand(command, usage)
	return command
}
