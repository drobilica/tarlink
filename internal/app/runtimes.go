package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/drobilica/tarlink/internal/filesystem"
	"github.com/drobilica/tarlink/internal/integrity"
	"github.com/drobilica/tarlink/internal/manifest"
	"github.com/drobilica/tarlink/internal/registry"
	taruntime "github.com/drobilica/tarlink/internal/runtime"
	"github.com/drobilica/tarlink/internal/state"
)

type RuntimeService interface {
	Runtimes(context.Context, bool) (VerifyReport, error)
	RepairRuntime(context.Context, string, bool) error
}

type runtimeChecks map[string]VerifyPayload

func (cache runtimeChecks) check(ctx context.Context, core *Core, v *manifest.Runtime) VerifyPayload {
	fp, err := v.Fingerprint()
	if p, ok := cache[fp]; ok && err == nil {
		return p
	}
	p := VerifyPayload{App: v.ID, Version: v.Version, Retention: "runtime", Status: "ok", Detail: "matches installation baseline"}
	var path string
	if err == nil {
		path, err = core.layout.RuntimePath(v.ID, v.Version, fp)
	}
	if err == nil {
		err = filesystem.CheckOwnedDirectoryWithin(core.layout.Home, path)
	}
	if err == nil {
		p.Changes, err = integrity.Verify(ctx, path, integrity.Identity{App: v.ID, Version: v.Version, Fingerprint: fp})
	}
	if err != nil {
		p.Status = "unavailable"
		p.Detail = err.Error()
	} else if len(p.Changes) > 0 {
		p.Status = "changed"
		p.Detail = fmt.Sprintf("%d differences", len(p.Changes))
	}
	cache[fp] = p
	return p
}

func (core *Core) Runtimes(ctx context.Context, verify bool) (VerifyReport, error) {
	states, err := core.installedStates()
	if err != nil {
		return VerifyReport{}, err
	}
	return core.runtimeReport(ctx, states, verify)
}

func (core *Core) runtimeReport(ctx context.Context, states []state.State, verify bool) (VerifyReport, error) {
	var report VerifyReport
	index := map[string]int{}
	cache := runtimeChecks{}
	for _, s := range states {
		for i, v := range []*manifest.Runtime{s.Runtime, s.PreviousRuntime} {
			if v == nil {
				continue
			}
			fp, err := v.Fingerprint()
			if err != nil {
				return report, err
			}
			pos, found := index[fp]
			if !found {
				pos = len(report.Payloads)
				index[fp] = pos
				p := VerifyPayload{App: v.ID, Retention: "runtime", Version: v.Version, Status: "referenced"}
				if verify {
					p = cache.check(ctx, core, v)
					if p.Status != "ok" {
						report.Issues++
					}
				}
				p.Detail = strings.TrimSpace(p.Detail + " " + fp + " used by")
				report.Payloads = append(report.Payloads, p)
			}
			report.Payloads[pos].Detail += " " + s.App + " (" + []string{"current", "previous"}[i] + ")"
		}
	}
	return report, ctx.Err()
}

// RepairRuntime selects an exact deployment by the application using it.
// Never acquire from a URL supplied by local state.
func (core *Core) RepairRuntime(ctx context.Context, id string, previous bool) error {
	if err := filesystem.ValidateID(id); err != nil {
		return err
	}
	return core.installer.WithLifecycle(ctx, func() error {
		s, err := state.LoadForApp(core.layout, id)
		if err != nil {
			return err
		}
		if err := s.ValidateForLayout(core.layout); err != nil {
			return err
		}
		runtime := s.Runtime
		entry := LockEntry{ID: id, Channel: s.Channel, Version: s.Current, Fingerprint: s.CurrentFingerprint}
		if previous {
			entry.Channel, entry.Version, entry.Fingerprint = s.PreviousChannel, s.Previous, s.PreviousFingerprint
			runtime = s.PreviousRuntime
		}
		if runtime == nil || s.Authority != "" {
			return errors.New("an installed official runtime-backed application is required")
		}
		catalog, err := registry.Open(filepath.Join(core.layout.Cache, "registry"))
		if err != nil {
			return fmt.Errorf("local catalog unavailable, run tarlink refresh: %w", err)
		}
		item, err := core.resolveLockEntry(catalog, entry)
		if err != nil {
			return err
		}
		if item.Runtime == nil {
			return errors.New("approved package has no runtime")
		}
		expected, err := runtime.Fingerprint()
		if err != nil {
			return err
		}
		actual, err := item.Runtime.Fingerprint()
		if err != nil || actual != expected {
			return errors.New("runtime fingerprint mismatch")
		}
		return taruntime.Repair(ctx, core.layout, core.installer.Client, item.Runtime, nil)
	})
}
