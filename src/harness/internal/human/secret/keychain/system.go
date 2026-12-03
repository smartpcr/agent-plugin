//go:build !darwin

package keychain

import (
	"errors"

	"github.com/zalando/go-keyring"
)

// System is the operating system's keychain: Windows Credential Manager, or
// the Secret Service over the session bus on Linux. Where neither runs, every
// call fails and Probe reports the keychain unavailable.
func System() Ring { return systemRing{} }

type systemRing struct{}

func (systemRing) Get(service, account string) (string, error) {
	v, err := keyring.Get(service, account)
	return v, notFound(err)
}

func (systemRing) Set(service, account, value string) error {
	return keyring.Set(service, account, value)
}

func (systemRing) Delete(service, account string) error {
	return notFound(keyring.Delete(service, account))
}

func notFound(err error) error {
	if errors.Is(err, keyring.ErrNotFound) {
		return ErrNotFound
	}
	return err
}
