package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/drobilica/tarlink/internal/artifactrepo"
	"github.com/drobilica/tarlink/internal/download"
	"github.com/drobilica/tarlink/internal/registry"
)

func (core *Core) RepositorySources() ([]string, error) {
	return artifactrepo.LoadSources(core.layout.RepositoryConfig)
}

func (core *Core) AddRepositorySource(value string) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	normalized, err := artifactrepo.NormalizeSource(value, cwd)
	if err != nil {
		return err
	}
	if err := artifactrepo.AddSource(core.layout.RepositoryConfig, normalized); err != nil {
		return err
	}
	core.installer.Client.Sources, err = artifactrepo.LoadSources(core.layout.RepositoryConfig)
	core.installer.Client.SourceConfigError = err
	return err
}

func (core *Core) RemoveRepositorySource(value string) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	normalized, err := artifactrepo.NormalizeSource(value, cwd)
	if err != nil {
		normalized = value
	}
	if err := artifactrepo.RemoveSource(core.layout.RepositoryConfig, normalized); err != nil {
		return err
	}
	core.installer.Client.Sources, err = artifactrepo.LoadSources(core.layout.RepositoryConfig)
	core.installer.Client.SourceConfigError = err
	return err
}

const repositoryRetention = "all-retained"

type RepositoryPlan struct {
	Acquire []artifactrepo.Status `json:"acquire"`
	Repair  []artifactrepo.Status `json:"repair"`
}

type RepositoryReport struct {
	Operation       string                        `json:"operation"`
	Revision        string                        `json:"revision"`
	FetchedAt       time.Time                     `json:"fetched_at"`
	Path            string                        `json:"path"`
	Selection       artifactrepo.Selection        `json:"selection"`
	Retention       string                        `json:"retention"`
	DryRun          bool                          `json:"dry_run"`
	Required        int                           `json:"required"`
	Downloaded      int                           `json:"downloaded"`
	Repaired        int                           `json:"repaired"`
	Unchanged       int                           `json:"unchanged"`
	Removed         int                           `json:"removed"`
	Missing         int                           `json:"missing"`
	Corrupt         int                           `json:"corrupt"`
	Retained        int                           `json:"retained"`
	Objects         []artifactrepo.Status         `json:"objects"`
	RetainedObjects []artifactrepo.RetainedObject `json:"retained_objects"`
	Plan            *RepositoryPlan               `json:"plan,omitempty"`
	Unsupported     []string                      `json:"unsupported,omitempty"`
	AvailableBytes  int64                         `json:"available_bytes,omitempty"`
}

func (core *Core) RepositoryInit(path string) error {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	return artifactrepo.Init(absolute)
}

func classifyPlanError(operation string, err error) error {
	if err == nil {
		return nil
	}
	var typed *Error
	if errors.As(err, &typed) {
		return err
	}
	message := err.Error()
	switch {
	case strings.Contains(message, "unknown application"),
		strings.Contains(message, "has no "),
		strings.Contains(message, "unsupported platform"),
		strings.Contains(message, "selection matched no retained releases"):
		return &Error{Code: CodeInvalidArguments, Op: operation, Err: err}
	default:
		return &Error{Code: CodeRegistry, Op: operation, Err: err}
	}
}

func repositoryFetch(core *Core) artifactrepo.Fetch {
	return func(ctx context.Context, url, algorithm, digest, destination string) error {
		client := core.installer.Client
		if client.ArtifactCache == "" && core.layout.Cache != "" {
			client.ArtifactCache = core.layout.ArtifactCacheRoot()
		}
		verified, err := client.OpenCachedVerified(ctx, download.VerifiedRequest{URL: url, Algorithm: algorithm, Digest: digest})
		if err != nil {
			return err
		}
		if verified != nil {
			defer verified.Close()
			if err := copyVerifiedTo(destination, verified.File); err != nil {
				return fmt.Errorf("%w: %v", artifactrepo.ErrDestinationWrite, err)
			}
			return nil
		}
		// A cache miss or corrupt object uses the existing destination-oriented
		// acquisition and never populates the persistent CAS.
		_, err = client.FetchArtifact(ctx, download.ArtifactRequest{
			URL: url, Algorithm: algorithm, Digest: digest, Destination: destination,
		})
		if errors.Is(err, download.ErrDestinationWrite) {
			return fmt.Errorf("%w: %v", artifactrepo.ErrDestinationWrite, err)
		}
		return err
	}
}

// copyVerifiedTo copies a verified cache object into the repository staging
// file. The repository must own its bytes, so the object is copied rather than
// linked.
func copyVerifiedTo(destination string, source *os.File) error {
	out, err := os.OpenFile(destination, os.O_WRONLY|os.O_TRUNC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, source); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func (core *Core) RepositoryVerify(ctx context.Context, path string) (RepositoryReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return RepositoryReport{}, err
	}
	report := RepositoryReport{Operation: "verify", Path: absolute, Retention: repositoryRetention}
	if _, statErr := os.Lstat(absolute); os.IsNotExist(statErr) {
		return report, &Error{Code: CodeNotFound, Op: "verify repository", Err: statErr}
	}
	healthy, corrupt, verifyErr := artifactrepo.VerifyAllCollect(ctx, absolute)
	if verifyErr != nil {
		return report, classify("verify repository", verifyErr)
	}
	report.Objects = append(append([]artifactrepo.Status{}, healthy...), corrupt...)
	report.Required = len(report.Objects)
	report.Unchanged = len(healthy)
	report.Corrupt = len(corrupt)
	if len(corrupt) != 0 {
		return report, &Error{Code: CodeChecksum, Op: "verify repository", Err: errors.New("repository objects failed digest verification")}
	}
	return report, nil
}

func (core *Core) RepositoryStatus(ctx context.Context, path string, selection artifactrepo.Selection) (RepositoryReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	catalog, err := registry.Open(filepath.Join(core.layout.Cache, "registry"))
	if err != nil {
		return RepositoryReport{}, classify("open validated registry", err)
	}
	plan, err := artifactrepo.BuildPlan(catalog, selection)
	if err != nil {
		return RepositoryReport{Operation: "status", Revision: catalog.Revision, FetchedAt: catalog.FetchedAt, Path: path, Selection: selection, Retention: repositoryRetention}, classifyPlanError("status repository", err)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return RepositoryReport{}, err
	}
	statuses, retained, inspectErr := artifactrepo.InspectRead(ctx, absolute, plan)
	if inspectErr != nil {
		return RepositoryReport{Operation: "status", Revision: catalog.Revision, FetchedAt: catalog.FetchedAt, Path: absolute, Selection: selection, Retention: repositoryRetention, Unsupported: plan.Unsupported}, classify("status repository", inspectErr)
	}
	report := RepositoryReport{
		Operation: "status", Revision: catalog.Revision, FetchedAt: catalog.FetchedAt,
		Path: absolute, Selection: selection, Retention: repositoryRetention,
		Required: len(statuses), Objects: statuses, RetainedObjects: retained, Unsupported: plan.Unsupported,
	}
	for _, status := range statuses {
		switch status.State {
		case artifactrepo.StateUnchanged:
			report.Unchanged++
		case artifactrepo.StateMissing:
			report.Missing++
		case artifactrepo.StateCorrupt:
			report.Corrupt++
		}
	}
	for _, extra := range retained {
		if extra.State == artifactrepo.StateRetained {
			report.Retained++
		}
	}
	if report.Corrupt != 0 {
		return report, &Error{Code: CodeChecksum, Op: "status repository", Err: errors.New("repository objects failed digest verification")}
	}
	if report.Missing != 0 {
		return report, &Error{Code: CodeNotFound, Op: "status repository", Err: errors.New("repository objects are missing")}
	}
	return report, nil
}

func (core *Core) RepositorySync(ctx context.Context, path string, selection artifactrepo.Selection, dryRun bool) (RepositoryReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if dryRun {
		catalog, err := registry.Open(filepath.Join(core.layout.Cache, "registry"))
		if err != nil {
			return RepositoryReport{}, classify("open validated registry", err)
		}
		plan, err := artifactrepo.BuildPlan(catalog, selection)
		if err != nil {
			return RepositoryReport{Operation: "sync", Revision: catalog.Revision, FetchedAt: catalog.FetchedAt, Path: path, Selection: selection, Retention: repositoryRetention, DryRun: true}, classifyPlanError("sync repository", err)
		}
		absolute, err := filepath.Abs(path)
		if err != nil {
			return RepositoryReport{}, err
		}
		statuses, retained, inspectErr := artifactrepo.InspectRead(ctx, absolute, plan)
		if inspectErr != nil {
			return RepositoryReport{Operation: "sync", Revision: catalog.Revision, FetchedAt: catalog.FetchedAt, Path: absolute, Selection: selection, Retention: repositoryRetention, DryRun: true, Unsupported: plan.Unsupported}, classify("sync repository", inspectErr)
		}
		report := RepositoryReport{
			Operation: "sync", Revision: catalog.Revision, FetchedAt: catalog.FetchedAt,
			Path: absolute, Selection: selection, Retention: repositoryRetention, DryRun: true,
			Required: len(statuses), Objects: statuses, RetainedObjects: retained, Unsupported: plan.Unsupported,
		}
		planned := &RepositoryPlan{}
		for _, status := range statuses {
			switch status.State {
			case artifactrepo.StateUnchanged:
				report.Unchanged++
			case artifactrepo.StateMissing:
				report.Missing++
				planned.Acquire = append(planned.Acquire, status)
			case artifactrepo.StateCorrupt:
				report.Corrupt++
				planned.Repair = append(planned.Repair, status)
			}
		}
		for _, extra := range retained {
			if extra.State == artifactrepo.StateRetained {
				report.Retained++
			}
		}
		report.Plan = planned
		return report, nil
	}
	catalog, err := core.catalog(ctx, nil)
	if err != nil {
		return RepositoryReport{}, err
	}
	plan, err := artifactrepo.BuildPlan(catalog, selection)
	if err != nil {
		return RepositoryReport{Operation: "sync", Revision: catalog.Revision, FetchedAt: catalog.FetchedAt, Path: path, Selection: selection, Retention: repositoryRetention}, classifyPlanError("sync repository", err)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return RepositoryReport{}, err
	}
	result, syncErr := artifactrepo.Reconcile(ctx, absolute, plan, repositoryFetch(core))
	report := RepositoryReport{
		Operation: "sync", Revision: catalog.Revision, FetchedAt: catalog.FetchedAt,
		Path: absolute, Selection: selection, Retention: repositoryRetention,
		Required: result.Required, Downloaded: result.Downloaded, Repaired: result.Repaired,
		Unchanged: result.Unchanged, Removed: result.Removed, Missing: result.Missing,
		Corrupt: result.Corrupt, Retained: result.Retained,
		Objects: result.Statuses, RetainedObjects: result.RetainedObjects, Unsupported: plan.Unsupported,
		AvailableBytes: result.AvailableBytes,
	}
	if syncErr != nil {
		return report, classify("sync repository", syncErr)
	}
	return report, nil
}
