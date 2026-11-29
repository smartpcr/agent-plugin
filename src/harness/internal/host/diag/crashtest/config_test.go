//go:build testhook

package crashtest

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
)

// TestConfigDecode is E2E-G4-04 in process: an unknown failure, a negative delay and
// a numeric delay are refused; the allowed values decode.
func TestConfigDecode(t *testing.T) {
	decode := func(s string) (Config, error) {
		var c Config
		if err := json.Unmarshal([]byte(s), &c); err != nil {
			return c, err
		}
		return c, c.Validate()
	}
	var ce *cordis.ConfigError
	if _, err := decode(`{"failure":"explode"}`); !errors.As(err, &ce) || len(ce.Issues) != 1 || ce.Issues[0].Path != "failure" ||
		!strings.Contains(ce.Issues[0].Message, `failure "explode" is not one of load, panic, fault`) {
		t.Errorf("explode: %v, want a config error naming the allowed values", err)
	}
	if _, err := decode(`{"failure":"panic","delay":"-1s"}`); !errors.As(err, &ce) || ce.Issues[0].Path != "delay" {
		t.Errorf("a negative delay: %v, want a config error on delay", err)
	}
	if _, err := decode(`{"failure":"panic","delay":100}`); err == nil {
		t.Error("a numeric delay decoded")
	}
	for _, f := range Failures {
		c, err := decode(`{"failure":"` + f + `","delay":"100ms"}`)
		if err != nil || c.Failure != f || c.Delay != 100*time.Millisecond {
			t.Errorf("%s: %+v, %v", f, c, err)
		}
	}
}
