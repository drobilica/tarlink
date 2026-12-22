package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/drobilica/tarlink/internal/app"
	"github.com/drobilica/tarlink/internal/version"
	"github.com/spf13/cobra"
)

const help = `TarLink manages verified portable Linux applications.

Usage:
  tarlink [--offline] <command> [options]

Offline:
  --offline    Install or repair using the validated local catalog and local artifacts

Discover applications:
  list         List installed applications (--available for the catalog)
  installed    Write versioned installed-application JSON
  search       Search applications
  info         Show application information
  versions     Show application versions

Manage applications:
  install      Install one or more applications
  lock         Write an installed-state lock snapshot
  update       Update one application or all installed applications
  self update  Upgrade TarLink itself
  rollback     Roll back an application
  uninstall    Uninstall one or more applications

Launch:
  run          Launch an installed application offline
  pin          Pin an installed application
  unpin        Unpin an installed application

Catalog:
  refresh      Refresh the application catalog
  private      Explicit private Recit enrollment and lifecycle

Maintenance:
  verify       Compare installed payloads with local integrity baselines
  recover      Reconcile an interrupted activation
  runtime      List, verify or repair shared runtimes
  storage      Report managed disk usage
  cache clean  Remove disposable artifact cache objects
  doctor       Audit TarLink-managed state
  repair       Restore an exact installed package and missing integration
  version      Show TarLink version (-v, --version)
  completion   Generate a Bash, Zsh, Fish, or PowerShell completion script

Repositories:
  repository   Manage static artifact repositories

Registry development:
  registry     Registry validation and maintainer tools

Run 'tarlink <command> --help' for command-specific help.
`

const registryHelp = `Registry maintenance commands:
  tarlink registry validate <path>
  tarlink registry check <path> [--app <id> | --old-root <path> | --all-artifacts]
  tarlink registry freshness <app> [--json]
  tarlink registry update [--upstream [--app <id>] [-n <count>]] [--json] | tarlink registry update --apply --registry <path> [--exclude-app <id>] [--dry-run] [--json]
  tarlink registry inspect <owner/repo | release-asset-url | https-artifact-url | manifest.yaml | directory> [--json] [--refresh]
  tarlink registry add <owner/repo | release-asset-url> [--non-interactive] [--json] [--dry-run] [--output <path> | --registry <path>] [--executable <path>] [--icon <path> | --no-icon]
  tarlink registry enable <app> --registry <path> [--dry-run] [--json]
  tarlink registry disable <app> --registry <path> [--dry-run] [--json]
  tarlink registry candidates [--changed] [--json] [--markdown]
  tarlink registry candidates discover --catalog <adapter:source> --registry <path> [--changed] [--json|--markdown|--output-dir <path>]
  tarlink registry blockers [--capability <capability>] [--json]
  tarlink registry icons <path> [--app <id>] [--fix] [--json]
`

type commandFailure struct {
	code   int
	err    error
	silent bool
}

func (e *commandFailure) Error() string { return e.err.Error() }
func (e *commandFailure) Unwrap() error { return e.err }

func invalidCommand(usage string) error {
	return &commandFailure{code: exitInvalidArguments, err: errors.New(usage)}
}

func exactArgs(count int, usage string) cobra.PositionalArgs {
	return func(_ *cobra.Command, args []string) error {
		if len(args) != count {
			return invalidCommand(usage)
		}
		for _, value := range args {
			if value == "" || strings.HasPrefix(value, "-") {
				return invalidCommand(usage)
			}
		}
		return nil
	}
}

func noArgs(usage string) cobra.PositionalArgs { return exactArgs(0, usage) }

func configureCommand(command *cobra.Command, usage string) {
	command.SilenceUsage = true
	command.SilenceErrors = true
	command.SetFlagErrorFunc(func(_ *cobra.Command, _ error) error { return invalidCommand(usage) })
	command.SetHelpFunc(func(command *cobra.Command, _ []string) {
		_, _ = fmt.Fprintln(command.OutOrStdout(), usage)
	})
}

// RegistryMaintainerCommand reports whether arguments select a registry
// maintainer subcommand that must not construct the Linux application runtime.
func RegistryMaintainerCommand(arguments []string) bool {
	if len(arguments) < 2 || arguments[0] != "registry" {
		return false
	}
	if arguments[1] == "update" {
		for _, argument := range arguments[2:] {
			if argument == "--apply" || strings.HasPrefix(argument, "--apply=") || argument == "--dry-run" || strings.HasPrefix(argument, "--dry-run=") || argument == "--registry" || strings.HasPrefix(argument, "--registry=") {
				return true
			}
		}
	}
	switch arguments[1] {
	case "validate", "inspect", "add", "enable", "disable", "candidates", "blockers", "icons":
		return true
	default:
		return false
	}
}

// MetaCommand reports whether Cobra can serve the request without any runtime.
func MetaCommand(arguments []string) bool {
	if len(arguments) == 0 {
		return false
	}
	if arguments[0] == "help" || arguments[0] == "completion" {
		return true
	}
	if arguments[0] == "registry" && (len(arguments) == 1 || len(arguments) == 2 && arguments[1] == "help") {
		return true
	}
	for _, argument := range arguments {
		if argument == "--help" || argument == "-h" {
			return true
		}
	}
	return len(arguments) == 1 && (arguments[0] == "version" || arguments[0] == "-v" || arguments[0] == "--version")
}

func (r Runner) Run(ctx context.Context, arguments []string) int {
	if r.Stdout == nil {
		r.Stdout = io.Discard
	}
	if r.Stderr == nil {
		r.Stderr = io.Discard
	}
	if r.Stdin == nil {
		r.Stdin = strings.NewReader("")
	}
	tuiStdout, tuiStderr := r.Stdout, r.Stderr
	progress := r.progress()
	r.Stdout = progressOutput{Writer: r.Stdout, finish: progress.finish}
	r.Stderr = progressOutput{Writer: r.Stderr, finish: progress.finish}

	root := r.rootCommand(progress, tuiStdout, tuiStderr)
	root.SetArgs(append([]string{}, arguments...))
	err := root.ExecuteContext(ctx)
	if err == nil {
		return 0
	}
	var failure *commandFailure
	if errors.As(err, &failure) {
		if !failure.silent {
			_, _ = fmt.Fprintln(r.Stderr, failure.err)
		}
		return failure.code
	}
	if strings.HasPrefix(err.Error(), "unknown command ") {
		return r.invalid("unknown command; run `tarlink help`")
	}
	return r.fail(err)
}

func (r Runner) rootCommand(progress *progressRenderer, tuiStdout, tuiStderr io.Writer) *cobra.Command {
	var versionFlag, offlineFlag bool
	root := &cobra.Command{
		Use:           "tarlink",
		Short:         "Manage verified portable Linux applications",
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(command *cobra.Command, _ []string) error {
			if !offlineFlag {
				return nil
			}
			if command.Name() != "install" && command.Name() != "repair" {
				return invalidCommand("--offline supports only install and repair")
			}
			service, ok := r.Service.(interface{ EnableOffline() })
			if !ok {
				return errors.New("offline mode is unavailable")
			}
			service.EnableOffline()
			return nil
		},
		RunE: func(command *cobra.Command, args []string) error {
			if len(args) != 0 {
				return invalidCommand("unknown command; run `tarlink help`")
			}
			if versionFlag {
				_, err := fmt.Fprintf(r.Stdout, "tarlink %s\n", version.Current)
				return err
			}
			if r.LaunchTUI == nil {
				return errors.New("TUI is unavailable")
			}
			return r.LaunchTUI(command.Context(), r.Service, tuiStdout, tuiStderr)
		},
	}
	root.SetOut(r.Stdout)
	root.SetErr(r.Stderr)
	root.SetIn(r.Stdin)
	root.SetHelpFunc(func(command *cobra.Command, _ []string) { _, _ = io.WriteString(command.OutOrStdout(), help) })
	root.SetFlagErrorFunc(func(*cobra.Command, error) error { return invalidCommand("unknown command; run `tarlink help`") })
	root.Flags().BoolVarP(&versionFlag, "version", "v", false, "show TarLink version")
	root.PersistentFlags().BoolVar(&offlineFlag, "offline", false, "install or repair using local catalog and artifacts only")
	root.CompletionOptions.DisableDefaultCmd = true

	root.AddCommand(
		r.versionCommand(), r.completionCommand(), r.refreshCommand(progress), r.searchCommand(), r.installCommand(progress),
		r.lockCommand(), r.selfCommand(progress), r.updateCommand(progress), r.repairCommand(progress), r.pinCommand(true), r.pinCommand(false),
		r.recoverCommand(), r.runtimeCommand(), r.storageCommand(), r.cacheCommand(), r.doctorCommand(), r.verifyCommand(), r.listCommand(), r.installedCommand(),
		r.infoCommand(), r.versionsCommand(), r.rollbackCommand(progress), r.uninstallCommand(progress),
		r.registryCommand(), r.repositoryCommand(), r.privateCommand(progress),
	)
	return root
}

func (r Runner) completionCommand() *cobra.Command {
	usage := "usage: tarlink completion <bash|zsh|fish|powershell>"
	command := &cobra.Command{
		Use:       "completion <bash|zsh|fish|powershell>",
		Short:     "Generate a shell completion script",
		ValidArgs: []string{"bash", "zsh", "fish", "powershell"},
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 1 {
				return invalidCommand(usage)
			}
			switch args[0] {
			case "bash", "zsh", "fish", "powershell":
				return nil
			default:
				return invalidCommand(usage)
			}
		},
		RunE: func(command *cobra.Command, args []string) error {
			switch args[0] {
			case "bash":
				return command.Root().GenBashCompletion(r.Stdout)
			case "zsh":
				return command.Root().GenZshCompletion(r.Stdout)
			case "fish":
				return command.Root().GenFishCompletion(r.Stdout, true)
			default:
				return command.Root().GenPowerShellCompletion(r.Stdout)
			}
		},
	}
	configureCommand(command, usage)
	return command
}

func (r Runner) requireService() (app.Service, error) {
	if r.Service == nil {
		return nil, errors.New("TarLink core is unavailable")
	}
	return r.Service, nil
}

func (r Runner) versionCommand() *cobra.Command {
	usage := "usage: tarlink version"
	command := &cobra.Command{Use: "version", Short: "Show TarLink version", Args: noArgs(usage), RunE: func(*cobra.Command, []string) error {
		_, err := fmt.Fprintf(r.Stdout, "tarlink %s\n", version.Current)
		return err
	}}
	configureCommand(command, usage)
	return command
}

func (r Runner) refreshCommand(progress *progressRenderer) *cobra.Command {
	usage := "usage: tarlink refresh"
	command := &cobra.Command{Use: "refresh", Short: "Refresh the application catalog", Args: noArgs(usage), RunE: func(command *cobra.Command, _ []string) error {
		return r.refreshCatalog(command, progress, false)
	}}
	configureCommand(command, usage)
	return command
}

func (r Runner) refreshCatalog(command *cobra.Command, progress *progressRenderer, jsonOutput bool) error {
	service, err := r.requireService()
	if err != nil {
		return err
	}
	checkedAt, err := service.SyncRegistry(command.Context(), progress.report)
	progress.finish()
	if err != nil {
		return err
	}
	if jsonOutput {
		return writeJSON(r.Stdout, struct {
			CheckedAt time.Time `json:"checked_at"`
		}{checkedAt.UTC()})
	}
	_, err = fmt.Fprintf(r.Stdout, "Application catalog refreshed. Checked at %s.\n", checkedAt.UTC().Format(time.RFC3339))
	return err
}

func (r Runner) searchCommand() *cobra.Command {
	usage := "usage: tarlink search <query> [--json]"
	var jsonOutput bool
	command := &cobra.Command{Use: "search <query>", Short: "Search applications", Args: exactArgs(1, usage), RunE: func(command *cobra.Command, args []string) error {
		service, err := r.requireService()
		if err != nil {
			return err
		}
		result, err := service.Search(command.Context(), args[0])
		if err != nil {
			return err
		}
		return r.printApplications(result, jsonOutput, "No applications found.")
	}}
	command.Flags().BoolVar(&jsonOutput, "json", false, "write JSON")
	configureCommand(command, usage)
	return command
}

func (r Runner) installCommand(progress *progressRenderer) *cobra.Command {
	usage := "usage: tarlink install <app>... [--force-path] [--offline] | tarlink install -f <path> [--force-path] [--offline]"
	var file string
	var forcePath bool
	command := &cobra.Command{Use: "install <app>...", Short: "Install applications", Args: func(_ *cobra.Command, args []string) error {
		if (file == "") == (len(args) == 0) {
			return invalidCommand(usage)
		}
		for _, value := range args {
			if value == "" || strings.HasPrefix(value, "-") {
				return invalidCommand(usage)
			}
		}
		return nil
	}, RunE: func(command *cobra.Command, args []string) error {
		service, err := r.requireService()
		if err != nil {
			return err
		}
		if file != "" {
			lockService, ok := service.(app.LockService)
			if !ok {
				return errors.New("lockfile installation is unavailable")
			}
			result, err := lockService.InstallLock(command.Context(), file, forcePath, progress.report)
			if err != nil {
				return err
			}
			return r.printBatch("Installed", result)
		}
		if len(args) > 1 {
			batch, ok := service.(app.BatchInstallOptionsService)
			if !ok {
				return errors.New("batch installation is unavailable")
			}
			result, err := batch.InstallBatchWithOptions(command.Context(), args, forcePath, progress.report)
			if err != nil {
				return err
			}
			return r.printBatch("Installed", result)
		}
		selector, err := app.ParseSelector(args[0])
		if err != nil {
			return invalidCommand(usage)
		}
		conflicts, err := service.CheckInstallPath(selector.App)
		if err != nil {
			return err
		}
		if len(conflicts) != 0 && !forcePath {
			if err := r.printPathConflicts(args[0], conflicts); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(r.Stderr, "Refusing to install %s because a PATH conflict was detected.\nRe-run with --force-path to acknowledge and install anyway.\n", args[0])
			return &commandFailure{code: exitConflict, err: errors.New("PATH conflict"), silent: true}
		}
		result, err := service.Install(command.Context(), args[0], progress.report)
		if err != nil {
			return err
		}
		return r.printResult("Installed", result)
	}}
	command.Flags().StringVarP(&file, "file", "f", "", "install from lock snapshot")
	command.Flags().BoolVar(&forcePath, "force-path", false, "acknowledge PATH conflicts")
	configureCommand(command, usage)
	return command
}

func (r Runner) lockCommand() *cobra.Command {
	usage := "usage: tarlink lock [--output <path>]"
	var output string
	command := &cobra.Command{Use: "lock", Short: "Write an installed-state lock snapshot", Args: noArgs(usage), RunE: func(command *cobra.Command, _ []string) error {
		service, err := r.requireService()
		if err != nil {
			return err
		}
		lockService, ok := service.(app.LockService)
		if !ok {
			return errors.New("lockfile snapshots are unavailable")
		}
		if err := lockService.WriteLock(command.Context(), output); err != nil {
			return err
		}
		if output == "" {
			output = "tarlink.lock"
		}
		_, err = fmt.Fprintf(r.Stdout, "Wrote lock snapshot to %s\n", output)
		return err
	}}
	command.AddCommand(r.checkLockCommand())
	command.Flags().StringVar(&output, "output", "", "output path")
	configureCommand(command, usage)
	return command
}

func (r Runner) selfCommand(progress *progressRenderer) *cobra.Command {
	cmd := &cobra.Command{Use: "self", Short: "Manage TarLink itself"}
	cmd.AddCommand(&cobra.Command{Use: "update", Short: "Upgrade the canonical TarLink binary", Args: noArgs("usage: tarlink self update"), RunE: func(c *cobra.Command, _ []string) error {
		service, err := r.requireService()
		if err != nil {
			return err
		}
		return r.upgradeTarLink(c.Context(), service, progress)
	}})
	return cmd
}

func (r Runner) updateCommand(progress *progressRenderer) *cobra.Command {
	usage := "usage: tarlink update <app> [--dry-run [--json]] | tarlink update --all [--dry-run [--json]]"
	var all, dryRun, jsonOutput bool
	command := &cobra.Command{Use: "update [app]", Short: "Update installed applications", Args: func(_ *cobra.Command, args []string) error {
		if jsonOutput && !dryRun {
			return invalidCommand(usage)
		}
		if all {
			if len(args) != 0 {
				return invalidCommand(usage)
			}
			return nil
		}
		return exactArgs(1, usage)(nil, args)
	}, RunE: func(command *cobra.Command, args []string) error {
		service, err := r.requireService()
		if err != nil {
			return err
		}
		if dryRun {
			planner, ok := service.(app.UpdatePlanService)
			if !ok {
				return errors.New("update planning is unavailable")
			}
			selection := args
			if all {
				selection = nil
			}
			plan, err := planner.PlanUpdates(command.Context(), selection)
			if err != nil {
				return err
			}
			return r.printUpdatePlan(plan, jsonOutput)
		}
		if all {
			result, err := service.UpdateAll(command.Context(), progress.report)
			if err != nil {
				return err
			}
			return r.printUpdateAll(result)
		}
		result, err := service.Update(command.Context(), args[0], progress.report)
		if err != nil {
			return err
		}
		return r.printResult("Updated", result)
	}}
	command.Flags().BoolVar(&all, "all", false, "update all installed applications")
	command.Flags().BoolVar(&dryRun, "dry-run", false, "preview updates without acquiring application artifacts")
	command.Flags().BoolVar(&jsonOutput, "json", false, "write the dry-run plan as JSON")
	configureCommand(command, usage)
	return command
}

func (r Runner) repairCommand(progress *progressRenderer) *cobra.Command {
	usage := "usage: tarlink repair <app> [--offline]"
	command := &cobra.Command{Use: "repair <app>", Short: "Restore an exact installed package and missing integration", Args: exactArgs(1, usage), RunE: func(command *cobra.Command, args []string) error {
		service, err := r.requireService()
		if err != nil {
			return err
		}
		repair, ok := service.(app.RepairService)
		if !ok {
			return errors.New("application repair is unavailable")
		}
		result, err := repair.Repair(command.Context(), args[0], progress.report)
		if err != nil {
			return err
		}
		return r.printResult("Repaired", result)
	}}
	configureCommand(command, usage)
	return command
}

func (r Runner) pinCommand(pin bool) *cobra.Command {
	name := "unpin"
	label := "Unpin"
	if pin {
		name = "pin"
		label = "Pin"
	}
	usage := "usage: tarlink " + name + " <app>"
	command := &cobra.Command{Use: name + " <app>", Short: label + " an installed application", Args: exactArgs(1, usage), RunE: func(command *cobra.Command, args []string) error {
		service, err := r.requireService()
		if err != nil {
			return err
		}
		pins, ok := service.(interface {
			Pin(context.Context, string) error
			Unpin(context.Context, string) error
		})
		if !ok {
			return errors.New("pinning is unavailable")
		}
		if pin {
			err = pins.Pin(command.Context(), args[0])
		} else {
			err = pins.Unpin(command.Context(), args[0])
		}
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(r.Stdout, "%s %s\n", label, args[0])
		return err
	}}
	configureCommand(command, usage)
	return command
}

func (r Runner) upgradeTarLink(ctx context.Context, service app.Service, progress *progressRenderer) error {
	value, err := service.UpgradeTarLink(ctx, progress.report)
	if err != nil {
		return err
	}
	if !value.UpgradeAvailable {
		_, err = fmt.Fprintf(r.Stdout, "TarLink %s is already up to date.\n", value.Current)
	} else {
		_, err = fmt.Fprintf(r.Stdout, "TarLink %s → %s\nTarLink upgraded to %s\n", value.Current, value.Latest, value.Latest)
	}
	return err
}

func (r Runner) doctorCommand() *cobra.Command {
	var jsonOutput bool
	usage := "usage: tarlink doctor [app] [--json]"
	command := &cobra.Command{Use: "doctor [app]", Short: "Audit TarLink-managed state", Args: cobra.MaximumNArgs(1), RunE: func(command *cobra.Command, args []string) error {
		service, err := r.requireService()
		if err != nil {
			return err
		}
		var report app.DoctorReport
		if len(args) == 1 {
			scoped, ok := service.(interface {
				DoctorFor(context.Context, string) (app.DoctorReport, error)
			})
			if !ok {
				return errors.New("scoped doctor unavailable")
			}
			report, err = scoped.DoctorFor(command.Context(), args[0])
		} else {
			report, err = service.Doctor(command.Context())
		}
		if err != nil {
			return err
		}
		if jsonOutput {
			err = writeJSON(r.Stdout, report)
		} else {
			err = r.printDoctor(report)
		}
		if err != nil {
			return err
		}
		if report.Errors > 0 {
			return &app.Error{Code: app.CodeStateCorrupt, Op: "doctor", Err: errors.New("integrity errors found")}
		}
		return nil
	}}
	command.Flags().BoolVar(&jsonOutput, "json", false, "write diagnostic JSON")
	configureCommand(command, usage)
	return command
}

func (r Runner) listCommand() *cobra.Command {
	usage := "usage: tarlink list [--available|--updates] [--json]"
	var availableOnly, updatesOnly, jsonOutput bool
	command := &cobra.Command{Use: "list", Short: "List installed applications", Args: noArgs(usage), PreRunE: func(*cobra.Command, []string) error {
		if availableOnly && updatesOnly {
			return invalidCommand(usage)
		}
		return nil
	}, RunE: func(command *cobra.Command, _ []string) error {
		service, err := r.requireService()
		if err != nil {
			return err
		}
		list := service.List
		if availableOnly || updatesOnly {
			list = service.ListAvailable
		}
		result, err := list(command.Context())
		if err != nil {
			return err
		}
		if !availableOnly {
			filtered := make([]app.Application, 0, len(result))
			for _, value := range result {
				if value.InstalledVersion != "" && (!updatesOnly || value.UpdateAvailable) {
					filtered = append(filtered, value)
				}
			}
			result = filtered
		}
		empty := "No applications found."
		if !availableOnly && !updatesOnly {
			empty = "No installed applications. Browse the catalog with `tarlink list --available`."
		} else if updatesOnly {
			empty = "No updates available."
		}
		return r.printApplications(result, jsonOutput, empty)
	}}
	command.Flags().BoolVar(&availableOnly, "available", false, "show available applications")
	command.Flags().BoolVar(&updatesOnly, "updates", false, "show available updates")
	command.Flags().BoolVar(&jsonOutput, "json", false, "write JSON")
	configureCommand(command, usage)
	return command
}

type installedContract struct {
	Version      int                    `json:"version"`
	Applications []installedApplication `json:"applications"`
}

type installedApplication struct {
	ID      string `json:"id"`
	Version string `json:"version"`
}

func (r Runner) installedCommand() *cobra.Command {
	usage := "usage: tarlink installed --json"
	var jsonOutput bool
	command := &cobra.Command{Use: "installed", Short: "Write versioned installed-application JSON", Args: noArgs(usage), PreRunE: func(*cobra.Command, []string) error {
		if !jsonOutput {
			return invalidCommand(usage)
		}
		return nil
	}, RunE: func(command *cobra.Command, _ []string) error {
		service, err := r.requireService()
		if err != nil {
			return err
		}
		values, err := service.List(command.Context())
		if err != nil {
			return err
		}
		applications := make([]installedApplication, 0, len(values))
		for _, value := range values {
			if value.InstalledVersion != "" {
				applications = append(applications, installedApplication{ID: value.ID, Version: value.InstalledVersion})
			}
		}
		sort.Slice(applications, func(i, j int) bool { return applications[i].ID < applications[j].ID })
		return writeJSON(r.Stdout, installedContract{Version: 1, Applications: applications})
	}}
	command.Flags().BoolVar(&jsonOutput, "json", false, "write the versioned machine contract")
	configureCommand(command, usage)
	return command
}

func (r Runner) infoCommand() *cobra.Command {
	usage := "usage: tarlink info <app> [--json]"
	var jsonOutput bool
	command := &cobra.Command{Use: "info <app>", Short: "Show application information", Args: exactArgs(1, usage), RunE: func(command *cobra.Command, args []string) error {
		service, err := r.requireService()
		if err != nil {
			return err
		}
		value, err := service.Info(command.Context(), args[0])
		if err != nil {
			return err
		}
		return r.printInfo(value, jsonOutput)
	}}
	command.Flags().BoolVar(&jsonOutput, "json", false, "write JSON")
	configureCommand(command, usage)
	return command
}

func (r Runner) versionsCommand() *cobra.Command {
	usage := "usage: tarlink versions <app> [--json]"
	var jsonOutput bool
	command := &cobra.Command{Use: "versions <app>", Short: "Show application versions", Args: exactArgs(1, usage), RunE: func(command *cobra.Command, args []string) error {
		service, err := r.requireService()
		if err != nil {
			return err
		}
		values, err := service.Versions(command.Context(), args[0])
		if err != nil {
			return err
		}
		return r.printVersions(args[0], values, jsonOutput)
	}}
	command.Flags().BoolVar(&jsonOutput, "json", false, "write JSON")
	configureCommand(command, usage)
	return command
}

func (r Runner) rollbackCommand(progress *progressRenderer) *cobra.Command {
	usage := "usage: tarlink rollback <app>"
	command := &cobra.Command{Use: "rollback <app>", Short: "Roll back an application", Args: exactArgs(1, usage), RunE: func(command *cobra.Command, args []string) error {
		service, err := r.requireService()
		if err != nil {
			return err
		}
		result, err := service.Rollback(command.Context(), args[0], progress.report)
		if err != nil {
			return err
		}
		return r.printResult("Rolled back", result)
	}}
	configureCommand(command, usage)
	return command
}

func (r Runner) uninstallCommand(progress *progressRenderer) *cobra.Command {
	usage := "usage: tarlink uninstall <app>... | tarlink uninstall --all"
	var all bool
	command := &cobra.Command{Use: "uninstall <app>...", Short: "Uninstall applications", Args: func(_ *cobra.Command, args []string) error {
		if all {
			if len(args) != 0 {
				return invalidCommand(usage)
			}
			return nil
		}
		if len(args) == 0 {
			return invalidCommand(usage)
		}
		for _, value := range args {
			if value == "" || strings.HasPrefix(value, "-") {
				return invalidCommand(usage)
			}
		}
		return nil
	}, RunE: func(command *cobra.Command, args []string) error {
		service, err := r.requireService()
		if err != nil {
			return err
		}
		if all {
			result, runErr := service.UninstallAll(command.Context(), progress.report)
			if printErr := r.printUninstallAll(result); printErr != nil {
				return printErr
			}
			return runErr
		}
		if len(args) > 1 {
			batch, ok := service.(app.BatchService)
			if !ok {
				return errors.New("batch uninstallation is unavailable")
			}
			result, err := batch.UninstallBatch(command.Context(), args, progress.report)
			if err != nil {
				return err
			}
			return r.printBatch("Uninstalled", result)
		}
		result, err := service.Uninstall(command.Context(), args[0], progress.report)
		if err != nil {
			return err
		}
		return r.printResult("Uninstalled", result)
	}}
	command.Flags().BoolVar(&all, "all", false, "uninstall all applications")
	configureCommand(command, usage)
	return command
}
