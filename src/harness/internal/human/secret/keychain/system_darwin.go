//go:build darwin

package keychain

import "errors"

// errNoMacBackend is every call's error on macOS: go-keyring would start
// /usr/bin/security itself there (DH-ADR-HUMAN-9), so it is not compiled in, and
// the own backend through the host starter returns with the macOS stage.
var errNoMacBackend = errors.New("the macOS keychain backend is not built in this release")

// System is the operating system's keychain; on macOS it is unavailable.
func System() Ring { return systemRing{} }

type systemRing struct{}

func (systemRing) Get(string, string) (string, error) { return "", errNoMacBackend }

func (systemRing) Set(string, string, string) error { return errNoMacBackend }

func (systemRing) Delete(string, string) error { return errNoMacBackend }
