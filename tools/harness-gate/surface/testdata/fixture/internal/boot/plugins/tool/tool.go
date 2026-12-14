// Package tool reaches config.Service.Apply through an interface method value:
// planted (rule 10).
package tool

import "github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"

type applier interface{ Apply() error }

func methodOf(a applier) func() error { return a.Apply }

func Run(s *config.Service) error { return methodOf(s)() }
