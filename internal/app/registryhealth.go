package app

// upstreamHealth describes the latest release scan, not the availability of
// previously pinned downloads. Never disable an app based on a transient error.
func upstreamHealth(r RegistryApplyResult) string {
	switch r.Status {
	case "updated", "would-update", "no-change":
		return "ok"
	case "skipped":
		if r.Reason == "disabled" {
			return "disabled"
		}
		return "unchecked"
	case "error":
		switch r.Reason {
		case "ambiguous_platform_asset", "missing_platform_asset", "desktop_icon_changed", "nested_archive":
			return "review"
		case "upstream_http_error":
			if r.HTTPStatus == 451 {
				return "blocked"
			}
		}
	}
	return "failed"
}
