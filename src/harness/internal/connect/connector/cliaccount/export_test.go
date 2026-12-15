package cliaccount

import "github.com/smartpcr/agent-plugin/src/harness/internal/tools"

// Shape is the shaper connector.cli registers on the tool registry.
func Shape(s *Service, c tools.Call, o tools.Outcome) tools.PostDecision { return s.shape(c, o) }
