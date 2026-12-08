// Package config stubs the configuration service.
package config

type Service struct{ applied int }

func (s *Service) Apply() error {
	s.applied++
	return nil
}
