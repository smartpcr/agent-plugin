package attachments

import "testing"

// SetSyncDir replaces the directory sync for one test.
func SetSyncDir(t testing.TB, f func(string) error) {
	old := syncDir
	syncDir = f
	t.Cleanup(func() { syncDir = old })
}

// SetBeforePublish replaces the hook run between staging and publishing a
// request image, for one test.
func SetBeforePublish(t testing.TB, f func(tmp string) error) {
	old := beforePublish
	beforePublish = f
	t.Cleanup(func() { beforePublish = old })
}
