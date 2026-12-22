package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"github.com/drobilica/tarlink/internal/archive"
	"github.com/drobilica/tarlink/internal/download"
	"github.com/drobilica/tarlink/internal/freshness"
	"github.com/drobilica/tarlink/internal/manifest"
	"github.com/drobilica/tarlink/internal/research"
	"go.yaml.in/yaml/v3"
)

// RegistryInspectOptions selects one local manifest, a bounded local tree, an
// exact GitHub release-asset URL, or an exact HTTPS artifact URL. It is
// advisory: registry validate remains the authoritative structural validation
// command.
type RegistryInspectOptions struct {
	Target  string
	Refresh bool
}

type RegistryManifestInspection struct {
	Path     string   `json:"path"`
	ID       string   `json:"id,omitempty"`
	Valid    bool     `json:"valid"`
	Checks   []string `json:"checks,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	Error    string   `json:"error,omitempty"`
}

type RegistryDirectoryInspection struct {
	Manifests int                          `json:"manifests"`
	Valid     int                          `json:"valid"`
	Warnings  int                          `json:"warnings"`
	Invalid   int                          `json:"invalid"`
	Results   []RegistryManifestInspection `json:"results"`
}

// RegistryCandidate separates mechanical facts from unresolved maintainer
// decisions. It is shared by inspect and add so their answers cannot drift.
type RegistryCandidate struct {
	Repository         string   `json:"repository,omitempty"`
	Release            string   `json:"release,omitempty"`
	Asset              string   `json:"asset,omitempty"`
	URL                string   `json:"url,omitempty"`
	Platform           string   `json:"platform,omitempty"`
	Archive            string   `json:"archive,omitempty"`
	SHA256             string   `json:"sha256,omitempty"`
	VerificationSource string   `json:"verification_source,omitempty"`
	Executable         string   `json:"executable,omitempty"`
	Icon               string   `json:"icon,omitempty"`
	RemoteIconURL      string   `json:"remote_icon_url,omitempty"`
	RemoteIconSHA256   string   `json:"remote_icon_sha256,omitempty"`
	Executables        []string `json:"executable_candidates,omitempty"`
	Icons              []string `json:"icon_candidates,omitempty"`
	Nested             []string `json:"nested_archive_candidates,omitempty"`
}

type RegistryRequiredInput struct {
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

type RegistryInspectionResult struct {
	Status       string                       `json:"status"`
	Candidate    *RegistryCandidate           `json:"candidate,omitempty"`
	Required     []RegistryRequiredInput      `json:"required,omitempty"`
	Manifest     *RegistryManifestInspection  `json:"manifest,omitempty"`
	Directory    *RegistryDirectoryInspection `json:"directory,omitempty"`
	Artifact     *research.Inspection         `json:"artifact,omitempty"`
	ArtifactURL  string                       `json:"artifact_url,omitempty"`
	ArtifactSize int64                        `json:"artifact_size,omitempty"`
}

type RegistryAddOptions struct {
	Target         string
	Refresh        bool
	NonInteractive bool
	ID             string
	Name           string
	Summary        string
	Categories     []string
	CreateBinLink  *bool
	Executable     string
	Icon           string
	NoIcon         bool
}

type RegistryAddResult struct {
	SuggestedUpstream string                  `json:"suggested_upstream_yaml,omitempty"`
	Status            string                  `json:"status"`
	Candidate         RegistryCandidate       `json:"resolved"`
	Required          []RegistryRequiredInput `json:"required,omitempty"`
	Manifest          *manifest.Document      `json:"manifest,omitempty"`
	YAML              []byte                  `json:"-"`
	Edit              *RegistryEditReport     `json:"edit,omitempty"`
	Output            string                  `json:"output,omitempty"`
}

// RegistryOnboardingService is maintainer-only and never changes an official
// registry. It deliberately lives outside the operational Service interface.
type RegistryOnboardingService interface {
	InspectRegistry(context.Context, RegistryInspectOptions) (RegistryInspectionResult, error)
	AddRegistry(context.Context, RegistryAddOptions) (RegistryAddResult, error)
}

func (m *Maintainer) InspectRegistry(ctx context.Context, options RegistryInspectOptions) (RegistryInspectionResult, error) {
	if strings.TrimSpace(options.Target) == "" {
		return RegistryInspectionResult{}, errors.New("inspection target is required")
	}
	if target, err := research.ParseReleaseAssetURL(options.Target); err == nil {
		candidate, required, err := m.deriveRegistryCandidate(ctx, target, options.Refresh)
		if err != nil {
			return RegistryInspectionResult{}, err
		}
		status := "ready"
		if len(required) != 0 {
			status = "needs-input"
		}
		return RegistryInspectionResult{Status: status, Candidate: &candidate, Required: required}, nil
	}
	if artifactURL, err := ParseRegistryHTTPSArtifactURL(options.Target); err == nil {
		return m.inspectHTTPSArtifact(ctx, artifactURL)
	}
	info, err := os.Lstat(options.Target)
	if err != nil {
		if isRegistryURLLike(options.Target) {
			return RegistryInspectionResult{}, invalidRegistryInspectionTarget(options.Target)
		}
		return RegistryInspectionResult{}, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return RegistryInspectionResult{}, errors.New("inspection target must not be a symlink")
	}
	if info.Mode().IsRegular() {
		value := inspectManifest(options.Target, options.Target)
		status := "ready"
		if !value.Valid {
			status = "invalid"
		}
		return RegistryInspectionResult{Status: status, Manifest: &value}, nil
	}
	if !info.IsDir() {
		return RegistryInspectionResult{}, errors.New("inspection target must be a GitHub release asset, HTTPS artifact URL, manifest, or directory")
	}
	directory, err := inspectDirectory(options.Target)
	if err != nil {
		return RegistryInspectionResult{}, err
	}
	status := "ready"
	if directory.Invalid != 0 {
		status = "invalid"
	}
	return RegistryInspectionResult{Status: status, Directory: &directory}, nil
}

// ParseRegistryHTTPSArtifactURL accepts one exact absolute HTTPS artifact URL:
// scheme https, non-empty host, no explicit port, no userinfo, no query, no
// fragment, and a non-empty absolute path naming the artifact. GitHub
// release-asset URLs keep their verified-GitHub-metadata behavior and never
// parse here; local paths never parse here. The returned string is the trimmed
// canonical input.
func ParseRegistryHTTPSArtifactURL(raw string) (string, error) {
	original := strings.TrimSpace(raw)
	u, err := url.Parse(original)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Port() != "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(original, "#") || u.Opaque != "" {
		return "", invalidRegistryInspectionTarget(raw)
	}
	if !strings.HasPrefix(u.EscapedPath(), "/") || strings.HasSuffix(u.EscapedPath(), "/") {
		return "", invalidRegistryInspectionTarget(raw)
	}
	name := path.Base(u.Path)
	if name == "" || name == "." || name == "/" || strings.ContainsAny(name, "\\\x00\r\n") {
		return "", invalidRegistryInspectionTarget(raw)
	}
	if _, err := research.ParseReleaseAssetURL(original); err == nil {
		return "", invalidRegistryInspectionTarget(raw)
	}
	return original, nil
}

// isRegistryURLLike reports whether a target looks like a URL rather than a
// local path, so malformed URLs are rejected as invalid inspection targets
// before any network access instead of falling through to repository lookup.
func isRegistryURLLike(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "//") || strings.Contains(trimmed, "://") {
		return true
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return false
	}
	return u.Scheme != "" || u.Host != ""
}

func invalidRegistryInspectionTarget(raw string) error {
	return &Error{Code: CodeInvalidArguments, Op: "registry inspect", Err: fmt.Errorf("invalid inspection target %q: want an exact https://host/absolute/path/artifact URL, a GitHub release asset URL, a manifest, or a directory", raw)}
}

// inspectHTTPSArtifact downloads the exact artifact bytes through the bounded
// HTTPS-only client and analyzes them with the existing static inspector. It
// never executes, mounts, or otherwise activates the artifact; the result is
// advisory evidence, exactly like the other inspect forms.
func (m *Maintainer) inspectHTTPSArtifact(ctx context.Context, artifactURL string) (RegistryInspectionResult, error) {
	parsed, err := url.Parse(artifactURL)
	if err != nil {
		return RegistryInspectionResult{}, invalidRegistryInspectionTarget(artifactURL)
	}
	name := path.Base(parsed.Path)
	format := archive.Format("")
	if strings.HasSuffix(strings.ToLower(name), ".appimage") {
		format = "appimage"
	}
	dir, err := os.MkdirTemp("", "tarlink-registry-inspect-")
	if err != nil {
		return RegistryInspectionResult{}, classify("registry inspect", err)
	}
	defer os.RemoveAll(dir)
	client := download.NewClient()
	if m.client != nil && m.client.HTTP != nil {
		client.HTTP = m.client.HTTP
	}
	fetched, err := client.FetchFile(ctx, download.FileRequest{URL: artifactURL, Destination: filepath.Join(dir, "artifact"), MaxBytes: download.DefaultMaxArtifactBytes})
	if err != nil {
		return RegistryInspectionResult{}, classify("registry inspect", err)
	}
	inspection, err := research.Inspect(ctx, research.Artifact{Path: fetched.Path, Temporary: true, Size: fetched.Bytes}, format, research.TargetArchitecture(name))
	if err != nil {
		return RegistryInspectionResult{}, classify("registry inspect", err)
	}
	return RegistryInspectionResult{Status: "ready", Artifact: &inspection, ArtifactURL: artifactURL, ArtifactSize: fetched.Bytes}, nil
}

func (m *Maintainer) AddRegistry(ctx context.Context, options RegistryAddOptions) (RegistryAddResult, error) {
	target, err := research.ParseReleaseAssetURL(options.Target)
	if err != nil {
		repo, repoErr := research.ParseRepository(options.Target)
		if repoErr != nil {
			return RegistryAddResult{}, errors.New("registry add requires a GitHub repository or exact GitHub release asset URL")
		}
		result, discoverErr := m.Research(ctx, ResearchOptions{Repository: string(repo), Refresh: options.Refresh, Inspect: true})
		if discoverErr != nil {
			return RegistryAddResult{}, discoverErr
		}
		if result.Status != "READY_FOR_REVIEW" || result.Asset.Name == "" {
			required := []RegistryRequiredInput{{Field: "artifact", Reason: "repository_discovery_" + strings.ToLower(result.Status)}}
			return RegistryAddResult{Status: "needs-input", Required: required}, nil
		}
		candidate, required := candidateFromResearch(result, canonicalReleaseAssetURL(repo, result.Release.Tag, result.Asset.Name))
		if candidate.Repository != "" && !options.NoIcon {
			required = selectRegistryIcon(ctx, m.onboardingClient(options.Refresh), &candidate, required)
		}
		return completeDerivedRegistryCandidate(candidate, required, options)
	}
	candidate, required, err := m.deriveRegistryCandidate(ctx, target, options.Refresh)
	if err != nil {
		return RegistryAddResult{}, err
	}
	return completeDerivedRegistryCandidate(candidate, required, options)
}

func applyRegistrySelections(candidate RegistryCandidate, options RegistryAddOptions) (RegistryCandidate, error) {
	if options.Icon != "" && options.NoIcon {
		return candidate, errors.New("select an icon or no icon, not both")
	}
	if options.Executable != "" {
		if !contains(candidate.Executables, options.Executable) {
			return candidate, errors.New("executable must be one of the inspected candidates")
		}
		candidate.Executable = options.Executable
	}
	if options.Icon != "" {
		if !contains(candidate.Icons, options.Icon) {
			return candidate, errors.New("icon must be one of the inspected archive candidates")
		}
		candidate.Icon = options.Icon
		candidate.RemoteIconURL, candidate.RemoteIconSHA256 = "", ""
	}
	if options.NoIcon {
		candidate.Icon, candidate.RemoteIconURL, candidate.RemoteIconSHA256 = "", "", ""
	}
	return candidate, nil
}

func completeDerivedRegistryCandidate(candidate RegistryCandidate, required []RegistryRequiredInput, options RegistryAddOptions) (RegistryAddResult, error) {
	candidate, err := applyRegistrySelections(candidate, options)
	if err != nil {
		return RegistryAddResult{}, err
	}
	var remaining []RegistryRequiredInput
	for _, input := range required {
		if input.Field == "executable" && input.Reason == "ambiguous_executables" && options.Executable != "" ||
			input.Field == "icon" && input.Reason == "ambiguous_icons" && (options.Icon != "" || options.NoIcon) {
			continue
		}
		remaining = append(remaining, input)
	}
	if len(remaining) != 0 {
		if len(options.Categories) == 0 {
			remaining = append(remaining, RegistryRequiredInput{Field: "categories", Reason: "semantic_category_required"})
		}
		return RegistryAddResult{Status: "needs-input", Candidate: candidate, Required: uniqueRequired(remaining)}, nil
	}
	return CompleteRegistryCandidate(candidate, options)
}

// candidateFromResearch projects the already inspected canonical result. It
// deliberately does not fetch or parse the release again.
func candidateFromResearch(result ResearchResult, assetURL string) (RegistryCandidate, []RegistryRequiredInput) {
	inspection := result.Inspection
	if inspection == nil {
		return RegistryCandidate{}, []RegistryRequiredInput{{Field: "artifact", Reason: "missing_analysis"}}
	}
	candidate := RegistryCandidate{Repository: string(result.Repository), Release: result.Release.Tag, Asset: result.Asset.Name, URL: assetURL, VerificationSource: registryVerificationSource(result.Provenance, assetURL), Archive: inspection.ArtifactType, SHA256: inspection.ComputedDigests["sha256"], Executables: append([]string(nil), inspection.Executables...), Icons: append([]string(nil), inspection.Icons...), Nested: append([]string(nil), inspection.Nested...)}
	if result.Analysis != nil {
		for _, a := range result.Analysis.Artifacts {
			if a.Asset.ID == result.Asset.ID {
				candidate.Platform = a.Platform
				break
			}
		}
	}
	var required []RegistryRequiredInput
	if candidate.Platform == "" {
		required = append(required, RegistryRequiredInput{Field: "platform", Reason: "ambiguous_platform"})
	}
	if candidate.Archive == "appimage" {
		candidate.Executable, candidate.Executables = "appimage", []string{"appimage"}
	} else if len(candidate.Executables) == 1 {
		candidate.Executable = candidate.Executables[0]
	} else if len(candidate.Executables) == 0 {
		required = append(required, RegistryRequiredInput{Field: "executable", Reason: "no_executable_candidate"})
	} else {
		required = append(required, RegistryRequiredInput{Field: "executable", Reason: "ambiguous_executables"})
	}
	if candidate.SHA256 == "" {
		required = append(required, RegistryRequiredInput{Field: "digest", Reason: "missing_sha256"})
	}
	for _, blocker := range inspection.Blockers {
		required = append(required, RegistryRequiredInput{Field: "artifact", Reason: strings.ToLower(blocker)})
	}
	if len(candidate.Nested) != 0 {
		required = append(required, RegistryRequiredInput{Field: "nested-archive", Reason: "nested_archive_requires_review"})
	}
	return candidate, required
}

func canonicalReleaseAssetURL(repo research.Repository, tag, asset string) string {
	parts := strings.Split(tag, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return "https://github.com/" + string(repo) + "/releases/download/" + strings.Join(parts, "/") + "/" + url.PathEscape(asset)
}

// CompleteRegistryCandidate applies reviewed maintainer decisions to a
// previously derived candidate. It performs no network or filesystem access.
func CompleteRegistryCandidate(candidate RegistryCandidate, options RegistryAddOptions) (RegistryAddResult, error) {
	candidate, err := applyRegistrySelections(candidate, options)
	if err != nil {
		return RegistryAddResult{}, err
	}
	if options.ID == "" {
		options.ID = defaultID(candidate.Repository)
	}
	if options.Name == "" {
		options.Name = defaultName(candidate.Repository)
	}
	if options.Summary == "" {
		options.Summary = "Portable Linux release of " + options.Name
	}
	var required []RegistryRequiredInput
	if len(options.Categories) == 0 {
		required = append(required, RegistryRequiredInput{Field: "categories", Reason: "semantic_category_required"})
	}
	if candidate.Executable != "" && options.CreateBinLink == nil && (contains(options.Categories, "games") || contains(options.Categories, "recompilation")) {
		required = append(required, RegistryRequiredInput{Field: "create-bin-link", Reason: "semantic_bin_link_policy_required"})
	}
	if len(required) != 0 {
		return RegistryAddResult{Status: "needs-input", Candidate: candidate, Required: uniqueRequired(required)}, nil
	}
	document, err := candidateDocument(candidate, options)
	if err != nil {
		return RegistryAddResult{}, err
	}
	yamlBytes, err := yaml.Marshal(document)
	if err != nil {
		return RegistryAddResult{}, err
	}
	if _, err := manifest.ParseBytes(yamlBytes); err != nil {
		return RegistryAddResult{}, fmt.Errorf("generated manifest: %w", err)
	}
	return RegistryAddResult{Status: "ready", Candidate: candidate, Manifest: document, YAML: yamlBytes, SuggestedUpstream: freshness.SuggestRule(options.ID, candidate.Repository, candidate.Release, candidate.Asset, candidate.Platform)}, nil
}

func (m *Maintainer) onboardingClient(refresh bool) *research.Client {
	client := &research.Client{CacheRoot: filepath.Join(m.layout.Cache, "registry-research"), Refresh: refresh}
	if m.client != nil {
		client.HTTP = m.client.HTTP
	}
	return client
}

func (m *Maintainer) deriveRegistryCandidate(ctx context.Context, target research.ReleaseAssetTarget, refresh bool) (RegistryCandidate, []RegistryRequiredInput, error) {
	client := m.onboardingClient(refresh)
	resolved, err := client.ResolveReleaseAsset(ctx, target)
	if err != nil {
		return RegistryCandidate{}, nil, err
	}
	release, asset := resolved.Release, resolved.Asset
	provenance := research.EvaluateProvenance(target.Repository, release, asset)
	format := archive.Format("")
	if strings.HasSuffix(strings.ToLower(asset.Name), ".appimage") {
		format = "appimage"
	}
	var inspection research.Inspection
	if provenance.Verdict == research.Acceptable {
		inspection, err = client.InspectAsset(ctx, asset, provenance, format, research.TargetArchitecture(asset.Name))
	} else {
		artifact, fetchErr := client.FetchUnverified(ctx, asset)
		if fetchErr != nil {
			return RegistryCandidate{}, nil, fetchErr
		}
		defer artifact.Cleanup()
		inspection, err = research.Inspect(ctx, artifact, format, research.TargetArchitecture(asset.Name))
	}
	if err != nil {
		return RegistryCandidate{}, nil, err
	}
	candidate := RegistryCandidate{Repository: string(target.Repository), Release: release.Tag, Asset: asset.Name, URL: target.URL, VerificationSource: registryVerificationSource(provenance, target.URL), Platform: research.InferPlatform(asset.Name), Archive: inspection.ArtifactType, SHA256: inspection.ComputedDigests["sha256"], Executables: append([]string(nil), inspection.Executables...), Icons: append([]string(nil), inspection.Icons...), Nested: append([]string(nil), inspection.Nested...)}
	if candidate.Archive == "appimage" {
		candidate.Executable = "appimage"
		candidate.Executables = []string{"appimage"}
	}
	if candidate.Platform == "" && strings.Contains(strings.ToLower(asset.Name), "linux") {
		candidate.Platform = research.InspectedPlatform(inspection)
	}
	sort.Strings(candidate.Executables)
	sort.Strings(candidate.Icons)
	sort.Strings(candidate.Nested)
	var required []RegistryRequiredInput
	if candidate.Platform == "" {
		required = append(required, RegistryRequiredInput{Field: "platform", Reason: "ambiguous_platform"})
	}
	if candidate.Archive == "" || candidate.Archive == "unknown" {
		required = append(required, RegistryRequiredInput{Field: "archive", Reason: "unsupported_artifact"})
	}
	if candidate.SHA256 == "" {
		return RegistryCandidate{}, nil, errors.New("local SHA-256 calculation failed")
	}
	if candidate.Executable != "" {
		// AppImages have one fixed opaque runtime path; archive candidates have
		// already been selected only when their static evidence is unique.
	} else if len(candidate.Executables) == 1 {
		candidate.Executable = candidate.Executables[0]
	} else if len(candidate.Executables) == 0 {
		required = append(required, RegistryRequiredInput{Field: "executable", Reason: "no_executable_candidate"})
	} else {
		required = append(required, RegistryRequiredInput{Field: "executable", Reason: "ambiguous_executables"})
	}
	required = selectRegistryIcon(ctx, client, &candidate, required)
	if len(candidate.Nested) != 0 {
		required = append(required, RegistryRequiredInput{Field: "nested-archive", Reason: "nested_archive_requires_review"})
	}
	for _, blocker := range inspection.Blockers {
		if blocker == "UNSUPPORTED_ARTIFACT" || blocker == "UNSUPPORTED_ARCH" {
			required = append(required, RegistryRequiredInput{Field: "artifact", Reason: strings.ToLower(blocker)})
		}
	}
	return candidate, uniqueRequired(required), nil
}

func selectRegistryIcon(ctx context.Context, client *research.Client, candidate *RegistryCandidate, required []RegistryRequiredInput) []RegistryRequiredInput {
	if len(candidate.Icons) == 1 {
		candidate.Icon = candidate.Icons[0]
	} else if len(candidate.Icons) > 1 {
		required = append(required, RegistryRequiredInput{Field: "icon", Reason: "ambiguous_icons"})
	}
	if candidate.Icon == "" && len(candidate.Icons) == 0 {
		if files, iconErr := client.DiscoverRepositoryIconCandidates(ctx, candidate.Repository, candidate.Release); iconErr == nil {
			type iconCandidate struct {
				file  research.RepositoryFile
				size  int
				score int
				data  []byte
			}
			valid := make([]iconCandidate, 0, 8)
			sort.Slice(files, func(i, j int) bool {
				si, sj := repositoryIconPathScore(files[i]), repositoryIconPathScore(files[j])
				if si != sj {
					return si > sj
				}
				return files[i].Path < files[j].Path
			})
			for _, file := range files {
				if len(valid) >= maxIconCandidates {
					break
				}
				if repositoryIconPathScore(file) == 0 {
					continue
				}
				data, fetchErr := client.FetchRepositoryFile(ctx, file)
				if fetchErr != nil {
					continue
				}
				size, sizeErr := manifest.IconSizeFromPNG(data)
				if sizeErr != nil {
					continue
				}
				valid = append(valid, iconCandidate{file: file, size: size, data: data, score: repositoryIconPathScore(file)})
			}
			sort.Slice(valid, func(i, j int) bool {
				if valid[i].score != valid[j].score {
					return valid[i].score > valid[j].score
				}
				return valid[i].file.Path < valid[j].file.Path
			})
			if len(valid) > 0 && (len(valid) == 1 || valid[0].score > valid[1].score) {
				digest := sha256.Sum256(valid[0].data)
				candidate.RemoteIconURL = valid[0].file.URL
				candidate.RemoteIconSHA256 = hex.EncodeToString(digest[:])
			} else if len(valid) > 1 {
				required = append(required, RegistryRequiredInput{Field: "icon", Reason: "ambiguous_icons"})
			}
		}
	}
	return required
}

func repositoryIconPathScore(file research.RepositoryFile) int {
	if file.IconReference != "" {
		// Desktop metadata is direct upstream evidence. Keep it in a separate
		// tier so a conventional filename cannot narrowly outrank it.
		return 1000
	}
	// Some projects ship a family of application icons as resources/<name>_<size>.png.
	// Require the repository name so unrelated game textures cannot win by size.
	if strings.EqualFold(path.Base(path.Dir(file.Path)), "resources") {
		name := strings.ToLower(path.Base(string(file.Repository)))
		base := strings.ToLower(path.Base(file.Path))
		for _, size := range []int{512, 256, 128} {
			if base == fmt.Sprintf("%s_%d.png", name, size) {
				return 400 + iconDimensionScore(size)
			}
		}
	}
	return fallbackTreeScore(file.Path)
}

func inspectManifest(path, display string) RegistryManifestInspection {
	result := RegistryManifestInspection{Path: display}
	f, err := os.Open(path)
	if err != nil {
		result.Error = err.Error()
		return result
	}
	defer f.Close()
	document, err := manifest.Parse(io.LimitReader(f, manifest.MaxManifestBytes+1))
	if err != nil {
		result.Error = err.Error()
		return result
	}
	result.Valid, result.ID = true, document.ID
	result.Checks = append(result.Checks, "schema v5")
	platforms := make([]string, 0, len(document.Platforms))
	for platform := range document.Platforms {
		platforms = append(platforms, platform)
	}
	sort.Strings(platforms)
	result.Checks = append(result.Checks, platforms...)
	if len(platforms) != 0 {
		if release, err := document.Platforms[platforms[0]].ReleaseHistory.ResolveDefault(); err == nil {
			result.Checks = append(result.Checks, "release "+release.Version, "archive "+release.Archive)
		}
	}
	result.Checks = append(result.Checks, strings.ToUpper(document.Release.Verification.Algorithm)+" declared", "executable declared")
	if document.Desktop != nil {
		result.Checks = append(result.Checks, "desktop integration declared")
		if document.Desktop.Icon != nil && document.Desktop.Icon.Path != "" {
			result.Checks = append(result.Checks, "archive icon declared")
		}
	}
	return result
}

func inspectDirectory(root string) (RegistryDirectoryInspection, error) {
	absolute, err := filepath.Abs(root)
	if err != nil {
		return RegistryDirectoryInspection{}, err
	}
	var paths []string
	err = filepath.WalkDir(absolute, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == absolute {
			return nil
		}
		rel, err := filepath.Rel(absolute, path)
		if err != nil {
			return err
		}
		depth := len(strings.Split(rel, string(os.PathSeparator)))
		if entry.IsDir() {
			if entry.Type()&os.ModeSymlink != 0 || depth > 2 {
				return filepath.SkipDir
			}
			return nil
		}
		if depth <= 3 && entry.Name() == "manifest.yaml" && entry.Type().IsRegular() {
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		return RegistryDirectoryInspection{}, err
	}
	sort.Strings(paths)
	result := RegistryDirectoryInspection{Manifests: len(paths), Results: make([]RegistryManifestInspection, 0, len(paths))}
	for _, path := range paths {
		rel, _ := filepath.Rel(absolute, path)
		value := inspectManifest(path, filepath.ToSlash(rel))
		result.Results = append(result.Results, value)
		if value.Valid {
			result.Valid++
		} else {
			result.Invalid++
		}
	}
	return result, nil
}

// registryVerificationSource preserves the upstream evidence already checked by
// inspection. Missing published digests retain an honest artifact origin.
func registryVerificationSource(provenance research.Provenance, artifactURL string) string {
	if provenance.Verdict == research.Acceptable && provenance.AssetID > 0 {
		return fmt.Sprintf("https://api.github.com/repos/%s/releases/assets/%d", provenance.Repository, provenance.AssetID)
	}
	return artifactURL
}

func candidateDocument(candidate RegistryCandidate, options RegistryAddOptions) (*manifest.Document, error) {
	source := candidate.VerificationSource
	if source == "" {
		source = candidate.URL
	}
	if candidate.Platform == "" || candidate.Archive == "" || candidate.Executable == "" {
		return nil, errors.New("candidate has unresolved required fields")
	}
	exeName := filepath.Base(candidate.Executable)
	if candidate.Archive == "elf" {
		exeName = options.ID
	}
	path := candidate.Executable
	if candidate.Archive == "appimage" {
		path = "appimage"
	}
	document := &manifest.Document{
		Schema: manifest.CurrentSchema, ID: options.ID, Name: options.Name,
		Summary: options.Summary, Homepage: "https://github.com/" + candidate.Repository,
		Categories: append([]string(nil), options.Categories...),
		Release: manifest.ReleaseDocument{
			Current: candidate.Release, Archive: candidate.Archive,
			Verification: manifest.ReleaseVerification{Algorithm: "sha256"},
			Releases: []manifest.ReleaseDefinition{{
				Version: candidate.Release,
				Artifacts: map[string]manifest.Artifact{
					candidate.Platform: {URL: candidate.URL, Verification: manifest.ArtifactVerification{Digest: candidate.SHA256, Source: source}},
				},
			}},
		},
		Application: manifest.ApplicationDefinition{Executable: &manifest.ExecutableDefinition{Name: exeName, Path: path, CreateBinLink: options.CreateBinLink}},
	}
	if candidate.Icon != "" && candidate.Archive != "appimage" {
		document.Desktop = &manifest.DesktopDefinition{Executable: exeName, Categories: desktopCategories(options.Categories), Icon: &manifest.DesktopIcon{Path: candidate.Icon}}
	} else if candidate.RemoteIconURL != "" {
		document.Desktop = &manifest.DesktopDefinition{Executable: exeName, Categories: desktopCategories(options.Categories), Icon: &manifest.DesktopIcon{URL: candidate.RemoteIconURL, SHA256: candidate.RemoteIconSHA256}}
	}
	return document, nil
}

func defaultID(repository string) string {
	part := repository
	if i := strings.LastIndex(part, "/"); i >= 0 {
		part = part[i+1:]
	}
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(part) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	return strings.Trim(b.String(), "-")
}
func defaultName(repository string) string {
	part := repository
	if i := strings.LastIndex(part, "/"); i >= 0 {
		part = part[i+1:]
	}
	return strings.ReplaceAll(strings.ReplaceAll(part, "-", " "), "_", " ")
}
func desktopCategories(categories []string) []string {
	for _, value := range categories {
		switch value {
		case "development", "game-development":
			return []string{"Development"}
		case "emulation":
			return []string{"Emulator"}
		case "games", "recompilation":
			return []string{"Game"}
		case "graphics":
			return []string{"Graphics"}
		}
	}
	return []string{"Utility"}
}
func contains(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}
func uniqueRequired(values []RegistryRequiredInput) []RegistryRequiredInput {
	sort.Slice(values, func(i, j int) bool {
		if values[i].Field == values[j].Field {
			return values[i].Reason < values[j].Reason
		}
		return values[i].Field < values[j].Field
	})
	result := values[:0]
	for _, value := range values {
		if len(result) == 0 || result[len(result)-1] != value {
			result = append(result, value)
		}
	}
	return result
}
