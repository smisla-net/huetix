package paymentcontract

import "strings"

// LocalCallbackPath identifies a server-created destination. No HTTP handler
// is mounted at this path.
func LocalCallbackPath(project string) string {
	return "/api/portal/demo-local/" + project
}

// ReservedLocalCallback recognizes both current and previously stored URLs.
// The delivery worker must also verify the immutable project, key and version.
func ReservedLocalCallback(destination, project string) bool {
	return project != "" && (strings.HasSuffix(destination, LocalCallbackPath(project)) ||
		strings.HasSuffix(destination, "/api/coss/demo-local/"+project))
}
