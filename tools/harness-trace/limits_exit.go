package main

// The closure check of the S47 exit table (M4-C-21): every row of the
// publication set is in the table once, with its platform, and was observed on
// that platform. A run id is known by the record's "Observations" table, which
// names the platform each run was made on; a macOS row is recorded
// `not run (macos-return-stage)` and cites no run (D-2).

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

const (
	exitHeading    = "## Exit table"
	obsHeading     = "## Observations"
	macosNotRun    = "not run (macos-return-stage)"
	laneLinux      = "linux"
	laneWindows    = "windows"
	exitColumns    = 7 // Unit | Step | Platform | Page | Surface | Test | Observation
	obsColumns     = 4 // Run id | Platform | Command | Observed
	exitColUnit    = 0
	exitColPlat    = 2
	exitColObserve = 6
)

var reRunID = regexp.MustCompile("`([^`]+)`")

// lanesFor is the platforms a row of platform p must be observed on; macOS is
// never run at M4, so a macOS-only row needs none and a macos+windows row only
// its Windows half.
func lanesFor(p string) []string {
	switch p {
	case platWindows, platMacOSWindows:
		return []string{laneWindows}
	case platLinuxWindows:
		return []string{laneLinux, laneWindows}
	case platMacOS:
		return nil
	default:
		return []string{laneLinux}
	}
}

// checkExitTable reads md's exit table and observations and names every row of
// set that is missing, duplicated, on the wrong platform or not observed on its
// own platform.
func checkExitTable(md string, set PublicationSet) []string {
	var problems []string
	runs := map[string]string{}
	for _, line := range strings.Split(mdSection(md, obsHeading), "\n") {
		cells := tableCells(line)
		if len(cells) != obsColumns || cells[0] == "Run id" {
			continue
		}
		id := strings.Trim(cells[0], "` ")
		if prev, dup := runs[id]; dup && prev != cells[1] {
			problems = append(problems, fmt.Sprintf("observation %s is recorded on %s and %s", id, prev, cells[1]))
		}
		runs[id] = cells[1]
	}
	seen := map[string]int{}
	for _, line := range strings.Split(mdSection(md, exitHeading), "\n") {
		cells := tableCells(line)
		if len(cells) != exitColumns || cells[exitColUnit] == "Unit" {
			continue
		}
		unit := strings.Trim(cells[exitColUnit], "` ")
		row, ok := set.row(unit)
		if !ok {
			continue // a row of a step this check does not cover, or not a member
		}
		if seen[unit]++; seen[unit] > 1 {
			problems = append(problems, fmt.Sprintf("%s is in the exit table twice", unit))
			continue
		}
		if plat := strings.Trim(cells[exitColPlat], "` "); plat != row.Platform {
			problems = append(problems, fmt.Sprintf("%s: platform %q, the publication set says %q", unit, plat, row.Platform))
		}
		problems = append(problems, checkObservation(unit, row.Platform, cells[exitColObserve], runs)...)
	}
	var missing []string
	for _, r := range set.Rows {
		if seen[r.Unit] == 0 {
			missing = append(missing, r.Unit)
		}
	}
	sort.Strings(missing)
	for _, u := range missing {
		problems = append(problems, fmt.Sprintf("%s is not in the exit table", u))
	}
	return problems
}

// checkObservation applies the platform rule to one exit-table cell.
func checkObservation(unit, plat, cell string, runs map[string]string) []string {
	cell = strings.TrimSpace(cell)
	label := strings.Contains(cell, macosNotRun)
	ids := reRunID.FindAllStringSubmatch(cell, -1)
	switch {
	case plat == platMacOS && (cell != macosNotRun || len(ids) > 0):
		return []string{fmt.Sprintf("%s: a macos row reads %q, want %q and no run", unit, cell, macosNotRun)}
	case plat == platMacOS:
		return nil
	case label && plat != platMacOSWindows:
		return []string{fmt.Sprintf("%s: %q on a %s row", unit, macosNotRun, plat)}
	case len(ids) == 0:
		return []string{fmt.Sprintf("%s: no observation run id (%s row)", unit, plat)}
	}
	var problems []string
	on := map[string]bool{}
	for _, m := range ids {
		lane, ok := runs[m[1]]
		if !ok {
			problems = append(problems, fmt.Sprintf("%s: run %s is not in the observations", unit, m[1]))
			continue
		}
		on[lane] = true
	}
	for _, need := range lanesFor(plat) {
		if !on[need] {
			problems = append(problems, fmt.Sprintf("%s: a %s row with no %s run", unit, plat, need))
		}
	}
	if plat == platMacOSWindows && !label {
		problems = append(problems, fmt.Sprintf("%s: the macOS half of a %s row must read %q", unit, plat, macosNotRun))
	}
	return problems
}
