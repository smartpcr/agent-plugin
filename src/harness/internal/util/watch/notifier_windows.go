//go:build windows

package watch

// perDirectory: on Windows each directory gets its own fsnotify watcher
// (dirNotifier), as fsnotify's Remove there can close a handle twice.
const perDirectory = true
