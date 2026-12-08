package acceptance

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// The harness:DSH-M5 keys of the index (implementation-plan Stage 1.2, tech-spec sec.
// 2.1 "Count check"): 15 guarded scenarios run in their build stages (50.9: 5, 52.14:
// 4, 54.7: 5, 56.10: 1) and 46 in DH-S-58, 61 executions. Every other M5 stage runs
// none and is listed [].

// M5IndexStages are the M5 keys the index lists once it lists any (DH-S-49..DH-S-59).
var M5IndexStages = []string{
	"DH-S-49", "DH-S-50", "DH-S-51", "DH-S-52", "DH-S-53", "DH-S-54",
	"DH-S-55", "DH-S-56", "DH-S-57", "DH-S-58", "DH-S-59",
}

// M5AcceptanceStage is the M5 stage that runs the real-environment batch.
const M5AcceptanceStage = "DH-S-58"

// M5GuardedIndex are the guarded scenarios of each M5 build stage, the batch of impl.md
// 50.9, 52.14, 54.7 and 56.10 (closure.M5GuardedBatches holds the same lists by step).
var M5GuardedIndex = map[string][]string{
	"DH-S-50": {"DH-E-STORE-3", "DH-E-STORE-4", "DH-E-VIEW-4", "DH-E-ELECTRONUPDATER-2", "DH-E-WEBAPP-3"},
	"DH-S-52": {"DH-E-BOOT-5", "DH-E-EXT-3", "DH-E-CONNECT-3", "DH-E-UISET-5"},
	"DH-S-54": {"DH-E-XFORGE-1", "DH-E-XFORGE-2", "DH-E-XFORGE-4", "DH-E-SUBAGENT-7", "DH-E-XFORGE-3"},
	"DH-S-56": {"DH-E-XINSPECT-4"},
}

// M5AcceptanceIndex are the 46 scenarios of DH-S-58, in the order of impl.md steps
// 58.1..58.19.
var M5AcceptanceIndex = []string{
	"DH-E-LLM-7", "DH-E-LLM-8", "DH-E-LLM-9", // 58.1
	"DH-E-HOST-3", "DH-E-UISET-2", "DH-E-HUMAN-5", "DH-E-ELECTRONUPDATER-1", // 58.2
	"DH-E-HOST-5", "DH-E-UISIDE-4", "DH-E-UICHAT-6", // 58.3
	"DH-E-CONNECT-2", "DH-E-CONNECT-4", // 58.4
	"DH-E-PTC-6", "DH-E-UIWORK-2", // 58.5
	"DH-E-PYSDK-4",                                                                                 // 58.6
	"DH-E-SUBAGENT-4", "DH-E-SUBAGENT-5", "DH-E-ACPSDK-2", "DH-E-CLAUDEAGENTSDK-1", "DH-E-CODEX-1", // 58.7
	"DH-E-OAR-1", "DH-E-XHOOKS-4", // 58.8
	"DH-E-MEDIA-4", "DH-E-XCUA-2", "DH-E-XCUA-3", // 58.9
	"DH-E-MEDIA-5", "DH-E-XCUA-1", // 58.10
	"DH-E-XCUA-4",                    // 58.11
	"DH-E-XHOOKS-1", "DH-E-XHOOKS-2", // 58.12
	"DH-E-XHOOKS-3",                                         // 58.13
	"DH-E-XHOOKS-5",                                         // 58.14
	"DH-E-XINSPECT-1", "DH-E-XINSPECT-2", "DH-E-XINSPECT-3", // 58.15
	"DH-E-XSHARE-1", "DH-E-XSHARE-2", // 58.16
	"DH-E-XMISC-1", "DH-E-XMISC-2", "DH-E-XMISC-3", "DH-E-XMISC-4", // 58.17
	"DH-E-HOST-10", "DH-E-HOST-12", // 58.18
	"DH-E-CONTEXT-6", "DH-E-CONNECT-8", "DH-E-MEDIA-6", // 58.19
}

// m5IndexStage reports whether id is an M5 key of the index (DH-S-49..DH-S-59).
func m5IndexStage(id string) bool {
	n, ok := StageNumber(id)
	return ok && n >= 49 && n <= 59
}

// checkM5Entry is CheckM5Index's rule for an entry under an M5 key: an M5 scenario is
// authored by an M5 build stage (DH-S-49..DH-S-57) at or before the stage that runs
// it, so a guarded scenario by its own build stage and a DH-S-58 one by the stage that
// builds what it proves (M5-W-5).
func checkM5Entry(executing string, e Entry) error {
	if !m5IndexStage(executing) {
		return nil
	}
	a, _ := StageNumber(e.Authored)
	x, _ := StageNumber(executing)
	if a < 49 || a > 57 || a > x {
		return fmt.Errorf("%s is indexed under %s but authored at %s; an M5 scenario is authored by an M5 build stage (DH-S-49..DH-S-57) at or before the stage that runs it", e.ID, executing, e.Authored)
	}
	return nil
}

// CheckM5Index holds the M5 keys of x to the plan (implementation-plan Stage 1.2): once
// x lists any of DH-S-49..DH-S-59 it lists all eleven, DH-S-58 exactly
// M5AcceptanceIndex, each guarded key exactly its M5GuardedIndex list, every other M5
// key [], no M5 scenario under a second key, and each M5 entry authored by an M5 build
// stage at or before the stage that runs it (checkM5Entry). An index with no M5 key
// (every fixture before harness:DSH-M5) passes.
func CheckM5Index(x *Index) error {
	if !slices.ContainsFunc(x.Stages, func(s Stage) bool { return m5IndexStage(s.ID) }) {
		return nil
	}
	where := map[string][]string{}
	for _, s := range x.Stages {
		for _, e := range s.Scenarios {
			where[e.ID] = append(where[e.ID], s.ID)
		}
	}
	var errs []error
	for _, id := range M5IndexStages {
		s, ok := x.Stage(id)
		if !ok {
			errs = append(errs, fmt.Errorf("%s does not list %s; the harness:DSH-M5 keys are DH-S-49..DH-S-59", IndexPath, id))
			continue
		}
		want := M5GuardedIndex[id]
		if id == M5AcceptanceStage {
			want = M5AcceptanceIndex
		}
		var got []string
		for _, e := range s.Scenarios {
			got = append(got, e.ID)
			if err := checkM5Entry(id, e); err != nil {
				errs = append(errs, err)
			}
		}
		if missing, extra := setDiff(want, got), setDiff(got, want); len(missing) > 0 || len(extra) > 0 {
			errs = append(errs, fmt.Errorf("%s lists %d scenarios, want %d: missing [%s], not its own [%s]", id, len(got), len(want), strings.Join(missing, ", "), strings.Join(extra, ", ")))
		}
	}
	for _, id := range slices.Concat(M5AcceptanceIndex, M5GuardedIndex["DH-S-50"], M5GuardedIndex["DH-S-52"], M5GuardedIndex["DH-S-54"], M5GuardedIndex["DH-S-56"]) {
		if n := len(where[id]); n > 1 {
			errs = append(errs, fmt.Errorf("%s is indexed %d times (%s); an M5 scenario runs in exactly one stage", id, n, strings.Join(where[id], ", ")))
		}
	}
	return errors.Join(errs...)
}

// setDiff returns the elements of a that b lacks, in a's order.
func setDiff(a, b []string) []string {
	var out []string
	for _, v := range a {
		if !slices.Contains(b, v) {
			out = append(out, v)
		}
	}
	return out
}
