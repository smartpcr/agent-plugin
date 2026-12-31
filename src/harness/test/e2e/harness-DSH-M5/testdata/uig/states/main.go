// Command states prints what GuardedBatchState says of DH-S-50 records. The Stage 3.8
// e2e suite lays it over tools/harness-gate, whose packages its own module cannot import.
// Its argument is a file with a JSON object of case name to record text; DH-S-48 counts
// as closed.
package main

import (
	"encoding/json"
	"log"
	"os"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

func main() {
	log.SetFlags(0)
	b, err := os.ReadFile(os.Args[1])
	if err != nil {
		log.Fatal(err)
	}
	var in map[string]string
	if err := json.Unmarshal(b, &in); err != nil {
		log.Fatal(err)
	}
	type said struct {
		Kind, State string
		Why         []string
	}
	out := map[string]said{}
	for name, text := range in {
		rec, err := closure.ParseRecord("DH-S-50.md", strings.NewReader(text))
		if err != nil {
			log.Fatalf("%s: %v", name, err)
		}
		state, why := closure.GuardedBatchState(closure.M5GuardedBatches["50.9"], rec, true)
		out[name] = said{rec.RunKind, string(state), why}
	}
	if err := json.NewEncoder(os.Stdout).Encode(out); err != nil {
		log.Fatal(err)
	}
}
