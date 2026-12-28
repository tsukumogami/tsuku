package platform

// SetOSReleasePathForTest makes DetectFamily read another file than
// /etc/os-release, and returns a function that undoes it.
// This is exported for use by other packages' tests.
func SetOSReleasePathForTest(path string) (restore func()) {
	old := osReleasePath
	osReleasePath = path
	return func() { osReleasePath = old }
}
