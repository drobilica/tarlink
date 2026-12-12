package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/drobilica/tarlink/internal/app"
	"github.com/drobilica/tarlink/internal/research"
	"github.com/spf13/cobra"
)

func (r Runner) registryCommand() *cobra.Command {
	command := &cobra.Command{Use: "registry", Short: "Registry validation and maintainer tools", RunE: func(command *cobra.Command, args []string) error {
		if len(args) == 1 && args[0] == "help" {
			_, err := io.WriteString(r.Stdout, registryHelp)
			return err
		}
		if len(args) != 0 {
			return invalidCommand("usage: tarlink registry <validate|check|freshness|update|inspect|add|enable|disable|candidates|blockers|icons> ...")
		}
		_, err := io.WriteString(r.Stdout, registryHelp)
		return err
	}}
	command.SetFlagErrorFunc(func(*cobra.Command, error) error {
		return invalidCommand("usage: tarlink registry <validate|check|freshness|update|inspect|add|enable|disable|candidates|blockers|icons> ...")
	})
	command.SetHelpFunc(func(command *cobra.Command, _ []string) { _, _ = io.WriteString(command.OutOrStdout(), registryHelp) })
	command.AddCommand(r.registryValidateCommand(), r.registryCheckCommand(), r.registryFreshnessCommand(), r.registryUpdateCommand(), r.registryInspectCommand(), r.registryAddCommand(), r.registryEnabledCommand(true), r.registryEnabledCommand(false), r.registryCandidatesCommand(), r.registryBlockersCommand(), r.registryIconsCommand())
	return command
}

func (r Runner) registryValidateCommand() *cobra.Command {
	usage := "usage: tarlink registry validate <path>"
	command := &cobra.Command{Use: "validate <path>", Short: "Validate a registry tree", Args: exactArgs(1, usage), RunE: func(command *cobra.Command, args []string) error {
		if r.Registry.Validation == nil {
			return errors.New("registry validation is unavailable")
		}
		if err := r.Registry.Validation.ValidateRegistry(command.Context(), args[0]); err != nil {
			return err
		}
		_, err := fmt.Fprintln(r.Stdout, "Registry is valid")
		return err
	}}
	configureCommand(command, usage)
	return command
}

func (r Runner) registryCheckCommand() *cobra.Command {
	usage := "usage: tarlink registry check <path> [--app <id> [--release <version> ...] | --old-root <path> | --all-artifacts]"
	var options app.RegistryCheckOptions
	command := &cobra.Command{Use: "check <path>", Short: "Check registry artifacts", Args: exactArgs(1, usage), PreRunE: func(*cobra.Command, []string) error {
		if len(options.Releases) > 0 && options.App == "" {
			return invalidCommand(usage)
		}
		selected := 0
		if options.App != "" {
			selected++
		}
		if options.OldRoot != "" {
			selected++
		}
		if options.AllArtifacts {
			selected++
		}
		if selected > 1 {
			return invalidCommand(usage)
		}
		return nil
	}, RunE: func(command *cobra.Command, args []string) error {
		service, err := r.requireService()
		if err != nil {
			return err
		}
		checker, ok := service.(app.RegistryCheckService)
		if !ok {
			return errors.New("registry checker is unavailable")
		}
		options.Root = args[0]
		result, err := checker.CheckRegistry(command.Context(), options)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(r.Stdout, "Registry is valid; materialized %d artifact(s)\n", result.Materialized)
		return err
	}}
	command.Flags().StringVar(&options.App, "app", "", "check one application")
	command.Flags().StringSliceVar(&options.Releases, "release", nil, "check only the given release version(s) of --app (repeatable)")
	command.Flags().StringVar(&options.OldRoot, "old-root", "", "previous registry tree")
	command.Flags().BoolVar(&options.AllArtifacts, "all-artifacts", false, "materialize all artifacts")
	configureCommand(command, usage)
	return command
}

func (r Runner) registryFreshnessCommand() *cobra.Command {
	usage := "usage: tarlink registry freshness <app> [--json]"
	var jsonOutput bool
	command := &cobra.Command{Use: "freshness <app>", Short: "Inspect upstream release freshness", Args: exactArgs(1, usage), RunE: func(command *cobra.Command, args []string) error {
		service, err := r.requireService()
		if err != nil {
			return err
		}
		fresh, ok := service.(app.FreshnessService)
		if !ok {
			return errors.New("registry freshness is unavailable")
		}
		report, err := fresh.Freshness(command.Context(), args[0])
		if err != nil {
			return err
		}
		return r.printFreshness(report, jsonOutput)
	}}
	command.Flags().BoolVar(&jsonOutput, "json", false, "write JSON")
	configureCommand(command, usage)
	return command
}

func (r Runner) registryInspectCommand() *cobra.Command {
	usage := "usage: tarlink registry inspect <owner/repo | release-asset-url | https-artifact-url | manifest.yaml | directory> [--json] [--refresh]"
	var jsonOutput, refresh bool
	var release, asset string
	command := &cobra.Command{Use: "inspect <target>", Short: "Inspect an upstream artifact", Args: exactArgs(1, usage), RunE: func(command *cobra.Command, args []string) error {
		target := args[0]
		_, directErr := research.ParseReleaseAssetURL(target)
		_, artifactErr := app.ParseRegistryHTTPSArtifactURL(target)
		_, localErr := os.Lstat(target)
		if directErr == nil || artifactErr == nil || localErr == nil {
			if release != "" || asset != "" {
				return invalidCommand(usage)
			}
			if r.Registry.Onboarding == nil {
				return errors.New("registry onboarding is unavailable")
			}
			value, err := r.Registry.Onboarding.InspectRegistry(command.Context(), app.RegistryInspectOptions{Target: target, Refresh: refresh})
			if err != nil {
				return err
			}
			if jsonOutput {
				return writeJSON(r.Stdout, value)
			}
			return r.printRegistryInspection(value)
		}
		if r.Registry.Research == nil {
			return errors.New("registry research is unavailable")
		}
		opts := app.ResearchOptions{Repository: target, Release: release, Asset: asset, Refresh: refresh, Inspect: true}
		value, err := r.Registry.Research.Research(command.Context(), opts)
		if err != nil {
			if !jsonOutput {
				return err
			}
			if value.Status == "ERROR" && value.Error != nil {
				_ = writeJSON(r.Stdout, value)
				return &commandFailure{code: exitCode(err), err: err, silent: true}
			}
			code := string(app.CodeOf(err))
			errorValue := map[string]any{"message": err.Error(), "reason_code": code}
			var failure *app.ResearchFailure
			if errors.As(err, &failure) {
				code = failure.ReasonCode
				errorValue["reason_code"] = code
				if failure.Kind != "" {
					errorValue["kind"] = failure.Kind
				}
				if failure.HTTPStatus != 0 {
					errorValue["http_status"] = failure.HTTPStatus
				}
			}
			_ = writeJSON(r.Stdout, map[string]any{"error": errorValue})
			return &commandFailure{code: exitCode(err), err: err, silent: true}
		}
		return r.printResearch(value, jsonOutput)
	}}
	command.Flags().BoolVar(&jsonOutput, "json", false, "write JSON")
	command.Flags().BoolVar(&refresh, "refresh", false, "refresh cached research")
	command.Flags().StringVar(&release, "release", "", "select a release")
	command.Flags().StringVar(&asset, "asset", "", "select an asset")
	configureCommand(command, usage)
	return command
}

func (r Runner) registryAddCommand() *cobra.Command {
	usage := "usage: tarlink registry add <owner/repo | release-asset-url> [--non-interactive] [--json] [--dry-run] [--output <path> | --registry <path>] [--executable <path>] [--icon <path> | --no-icon]"
	var options app.RegistryAddOptions
	var jsonOutput, dryRun, createBinLink, noCreateBinLink bool
	var output, categories, registryRoot string
	command := &cobra.Command{Use: "add <owner/repo | release-asset-url>", Short: "Construct a candidate manifest", Args: exactArgs(1, usage), PreRunE: func(*cobra.Command, []string) error {
		if jsonOutput && !options.NonInteractive || dryRun && output != "" || output != "" && registryRoot != "" || createBinLink && noCreateBinLink || options.Icon != "" && options.NoIcon {
			return invalidCommand(usage)
		}
		return nil
	}, RunE: func(command *cobra.Command, args []string) error {
		if r.Registry.Onboarding == nil {
			return errors.New("registry onboarding is unavailable")
		}
		options.Target = args[0]
		options.Categories = splitCSV(categories)
		if createBinLink {
			value := true
			options.CreateBinLink = &value
		} else if noCreateBinLink {
			value := false
			options.CreateBinLink = &value
		}
		value, err := r.Registry.Onboarding.AddRegistry(command.Context(), options)
		if err != nil {
			return err
		}
		if !options.NonInteractive && value.Status == "needs-input" {
			if err = r.printCandidate(value.Candidate); err != nil {
				return err
			}
			options, value.Candidate, err = r.promptRegistryAdd(options, value.Candidate, value.Required)
			if err != nil {
				return err
			}
			value, err = app.CompleteRegistryCandidate(value.Candidate, options)
			if err != nil {
				return err
			}
		}
		if value.Status == "needs-input" && jsonOutput {
			if err := writeJSON(r.Stdout, value); err != nil {
				return err
			}
			return &commandFailure{code: 2, err: errors.New("registry add needs input"), silent: true}
		}
		if value.Status == "needs-input" {
			return fmt.Errorf("registry add needs input: %s", requiredFields(value.Required))
		}
		if registryRoot != "" {
			if r.Registry.Editing == nil {
				return errors.New("registry editing is unavailable")
			}
			report, err := r.Registry.Editing.EditRegistry(command.Context(), app.RegistryEditOptions{Root: registryRoot, Add: value.YAML, DryRun: dryRun})
			if err != nil {
				return err
			}
			value.Edit = &report
		} else if output != "" {
			if err := writeNewFile(output, value.YAML); err != nil {
				return err
			}
			value.Output = output
		}
		if jsonOutput {
			return writeJSON(r.Stdout, value)
		}
		if value.Edit != nil {
			return r.printRegistryEdit(*value.Edit)
		}
		if dryRun {
			_, err = fmt.Fprintf(r.Stdout, "Candidate manifest (dry run):\n%s", value.YAML)
			return err
		}
		if output != "" {
			_, err = fmt.Fprintf(r.Stdout, "Wrote candidate manifest to %s\n", output)
			return err
		}
		_, err = r.Stdout.Write(value.YAML)
		return err
	}}
	command.Flags().BoolVar(&options.NonInteractive, "non-interactive", false, "do not prompt")
	command.Flags().BoolVar(&jsonOutput, "json", false, "write JSON")
	command.Flags().BoolVar(&dryRun, "dry-run", false, "print candidate YAML")
	command.Flags().BoolVar(&options.Refresh, "refresh", false, "refresh cached research")
	command.Flags().StringVar(&options.ID, "id", "", "application ID")
	command.Flags().StringVar(&options.Name, "name", "", "application name")
	command.Flags().StringVar(&options.Summary, "summary", "", "application summary")
	command.Flags().StringVar(&categories, "categories", "", "comma-separated categories")
	command.Flags().StringVar(&output, "output", "", "output path")
	command.Flags().StringVar(&registryRoot, "registry", "", "stage a new application in this local registry")
	command.Flags().StringVar(&options.Executable, "executable", "", "select an inspected executable path")
	command.Flags().StringVar(&options.Icon, "icon", "", "select an inspected archive icon path")
	command.Flags().BoolVar(&options.NoIcon, "no-icon", false, "omit desktop integration")
	command.Flags().BoolVar(&createBinLink, "create-bin-link", false, "create a command link")
	command.Flags().BoolVar(&noCreateBinLink, "no-create-bin-link", false, "do not create a command link")
	configureCommand(command, usage)
	return command
}

func (r Runner) registryEnabledCommand(enabled bool) *cobra.Command {
	action := "disable"
	if enabled {
		action = "enable"
	}
	usage := "usage: tarlink registry " + action + " <app> --registry <path> [--dry-run] [--json]"
	var root string
	var dryRun, jsonOutput bool
	command := &cobra.Command{Use: action + " <app>", Short: "Set application catalog availability to " + action + "d", Args: exactArgs(1, usage), PreRunE: func(*cobra.Command, []string) error {
		if root == "" {
			return invalidCommand(usage)
		}
		return nil
	}, RunE: func(command *cobra.Command, args []string) error {
		if r.Registry.Editing == nil {
			return errors.New("registry editing is unavailable")
		}
		report, err := r.Registry.Editing.EditRegistry(command.Context(), app.RegistryEditOptions{Root: root, ID: args[0], Enabled: &enabled, DryRun: dryRun})
		if err != nil {
			return err
		}
		if jsonOutput {
			return writeJSON(r.Stdout, report)
		}
		return r.printRegistryEdit(report)
	}}
	command.Flags().StringVar(&root, "registry", "", "local registry checkout")
	command.Flags().BoolVar(&dryRun, "dry-run", false, "validate without changing the checkout")
	command.Flags().BoolVar(&jsonOutput, "json", false, "write JSON")
	configureCommand(command, usage)
	return command
}

func (r Runner) printRegistryEdit(report app.RegistryEditReport) error {
	state := "unchanged"
	if report.Changed {
		state = "planned"
	}
	if report.Written {
		state = "staged"
	}
	_, err := fmt.Fprintf(r.Stdout, "%s %s: %s (%s); registry checks and a pull-request merge remain required\n", report.Action, report.ID, report.Path, state)
	return err
}

func (r Runner) registryCandidatesCommand() *cobra.Command {
	usage := "usage: tarlink registry candidates [--changed] [--json] [--markdown]"
	var changed, jsonOutput, markdown bool
	command := &cobra.Command{Use: "candidates", Short: "Review registry research candidates", Args: noArgs(usage), RunE: func(command *cobra.Command, _ []string) error {
		if r.Registry.Candidates == nil {
			return errors.New("candidate ledger is unavailable")
		}
		if jsonOutput && markdown {
			return invalidCommand(usage + ": --json and --markdown are mutually exclusive")
		}
		if changed && markdown {
			return invalidCommand(usage + ": --changed and --markdown are mutually exclusive")
		}
		if changed {
			value, err := r.Registry.Candidates.CandidateChanges(command.Context())
			if err != nil {
				return err
			}
			if jsonOutput {
				return writeJSON(r.Stdout, value)
			}
			return printChanges(r.Stdout, value)
		}
		value, err := r.Registry.Candidates.CandidateLedger()
		if err != nil {
			return err
		}
		if jsonOutput {
			return writeJSON(r.Stdout, value)
		}
		if markdown {
			_, err := io.WriteString(r.Stdout, research.RenderCandidateReport(value))
			return err
		}
		for _, candidate := range value.Candidates {
			if _, err := fmt.Fprintf(r.Stdout, "%-24s %-10s %s\n", candidate.ID, candidate.Status, candidate.Upstream); err != nil {
				return err
			}
		}
		return nil
	}}
	command.AddCommand(r.registryCandidatesDiscoverCommand())
	command.Flags().BoolVar(&changed, "changed", false, "show changed candidates")
	command.Flags().BoolVar(&jsonOutput, "json", false, "write JSON")
	command.Flags().BoolVar(&markdown, "markdown", false, "write Markdown research report")
	configureCommand(command, usage)
	return command
}

func (r Runner) registryCandidatesDiscoverCommand() *cobra.Command {
	usage := "usage: tarlink registry candidates discover --catalog <adapter:source> --registry <path> [--changed] [--json|--markdown|--output-dir <path>]"
	var catalog, registryRoot, outputDir string
	var changed, jsonOutput, markdown bool
	command := &cobra.Command{Use: "discover", Short: "Compare an external catalog with a local registry", Args: noArgs(usage), RunE: func(command *cobra.Command, _ []string) error {
		if strings.TrimSpace(catalog) == "" || strings.TrimSpace(registryRoot) == "" {
			return invalidCommand(usage)
		}
		paired := command.Flags().Changed("output-dir")
		if (jsonOutput && markdown) || (jsonOutput && paired) || (markdown && paired) {
			return invalidCommand(usage + ": --json, --markdown, and --output-dir are mutually exclusive")
		}
		if paired && strings.TrimSpace(outputDir) == "" {
			return invalidCommand(usage + ": --output-dir requires a path")
		}
		if r.Registry.Discovery == nil {
			return errors.New("catalog discovery is unavailable")
		}
		report, err := r.Registry.Discovery.DiscoverCandidates(command.Context(), research.DiscoveryOptions{Catalog: catalog, Registry: registryRoot, Changed: changed})
		if err != nil {
			return err
		}
		if err := research.ValidateDiscoveryReport(report); err != nil {
			return err
		}
		if paired {
			return research.WriteDiscoveryReports(outputDir, report)
		}
		if jsonOutput {
			return writeJSON(r.Stdout, report)
		}
		return research.RenderDiscovery(r.Stdout, report, markdown)
	}}
	command.Flags().StringVar(&catalog, "catalog", "", "external catalog adapter and source")
	command.Flags().StringVar(&registryRoot, "registry", "", "explicit local registry root")
	command.Flags().BoolVar(&changed, "changed", false, "show new, changed, unsupported, and ambiguous entries")
	command.Flags().BoolVar(&jsonOutput, "json", false, "write deterministic JSON")
	command.Flags().BoolVar(&markdown, "markdown", false, "write deterministic Markdown")
	command.Flags().StringVar(&outputDir, "output-dir", "", "write discovery.json and discovery.md")
	configureCommand(command, usage)
	return command
}

func (r Runner) registryBlockersCommand() *cobra.Command {
	usage := "usage: tarlink registry blockers [--capability <capability>] [--json]"
	var capability string
	var jsonOutput bool
	command := &cobra.Command{Use: "blockers", Short: "Summarize candidate blockers", Args: noArgs(usage), RunE: func(*cobra.Command, []string) error {
		if r.Registry.Blockers == nil {
			return errors.New("blocker analysis is unavailable")
		}
		if capability == "" {
			values, err := r.Registry.Blockers.Blockers("")
			if err != nil {
				return err
			}
			if jsonOutput {
				return writeJSON(r.Stdout, values)
			}
			for _, value := range values {
				if _, err := fmt.Fprintf(r.Stdout, "%-32s %d\n", value.Blocker, value.Count); err != nil {
					return err
				}
			}
			return nil
		}
		values, err := r.Registry.Blockers.CapabilityPreflight(capability)
		if err != nil {
			return err
		}
		if jsonOutput {
			return writeJSON(r.Stdout, values)
		}
		return printCapability(r.Stdout, values)
	}}
	command.Flags().StringVar(&capability, "capability", "", "analyze a capability")
	command.Flags().BoolVar(&jsonOutput, "json", false, "write JSON")
	configureCommand(command, usage)
	return command
}

func (r Runner) registryIconsCommand() *cobra.Command {
	usage := "usage: tarlink registry icons <path> [--app <id>] [--fix] [--json]"
	var options app.RegistryIconOptions
	var jsonOutput bool
	command := &cobra.Command{Use: "icons <path>", Short: "Audit registry desktop icons", Args: exactArgs(1, usage), RunE: func(command *cobra.Command, args []string) error {
		if r.Registry.Icons == nil {
			return errors.New("registry icon maintenance is unavailable")
		}
		options.Root = args[0]
		report, err := r.Registry.Icons.RegistryIcons(command.Context(), options)
		if err != nil {
			return err
		}
		if jsonOutput {
			return writeJSON(r.Stdout, report)
		}
		for _, result := range report.Results {
			if _, err := fmt.Fprintf(r.Stdout, "%-24s %-8s %s\n", result.App, result.Status, result.Error); err != nil {
				return err
			}
		}
		return nil
	}}
	command.Flags().StringVar(&options.App, "app", "", "select an application")
	command.Flags().BoolVar(&options.Fix, "fix", false, "repair icon metadata")
	command.Flags().BoolVar(&jsonOutput, "json", false, "write JSON")
	configureCommand(command, usage)
	return command
}
