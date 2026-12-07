//go:build e2e

package caltime

// E2EZoneDataSource runs ZoneDataSource's search with injected seams: getenv for
// the environment, exists for the file probe, goroot for the Go installation and
// goos for the platform. An e2e scenario reaches each of the four answers with it
// on any lane. Only the e2e build (-tags e2e) has it; the package's own tests call
// zoneDataSource directly.
func E2EZoneDataSource(getenv func(string) string, exists func(path string) bool, goroot, goos string) string {
	return zoneDataSource(zoneProbe{getenv: getenv, exists: exists, goroot: goroot, goos: goos})
}
