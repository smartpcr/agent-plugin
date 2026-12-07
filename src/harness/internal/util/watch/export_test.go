package watch

// NewDirNotifier is the per-directory notifier NewFSNotifier returns on Windows,
// so its tests run on every system.
func NewDirNotifier() (Notifier, error) { return newDirNotifier(), nil }
