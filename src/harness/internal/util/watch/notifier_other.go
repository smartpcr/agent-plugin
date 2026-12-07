//go:build !windows

package watch

// perDirectory: elsewhere one fsnotify watcher holds every directory.
const perDirectory = false
