package main

// The closure check of the S47 exit table (M4-C-21): every row of the
// publication set is in the table once, with its platform, and was observed on
// that platform. A run id is known by the record's "Observations" table, which
// names the platform each run was made on; a macOS row is recorded
// `not run (macos-return-stage)` and cites no run (D-2). A row's Page is one
// relative link to its group's page. Its Surface is `page text only` exactly
// when limitSurfaces has no surface for it, and otherwise the text the page shows
// for it; a row with a surface names its asserting tests, and each must exist in
// the repository.

import (
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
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
	exitColPage    = 3
	exitColSurface = 4
	exitColTest    = 5
	exitColObserve = 6
)

// limitsDir is the repository directory of the known-limits pages.
const limitsDir = "docs/harness/limits/"

var (
	reRunID    = regexp.MustCompile("`([^`]+)`")
	reTestFunc = regexp.MustCompile(`(?m)^func (Test\w+)\(`)
	reMDLink   = regexp.MustCompile(`\[([^\]]*)\]\(([^)\s]*)\)`)
)

// repoTests is the name of every Go test function under the repository's
// source and tool trees.
func repoTests(repo string) (map[string]bool, error) {
	tests := map[string]bool{}
	for _, top := range []string{"src", "tools"} {
		err := filepath.WalkDir(filepath.Join(repo, top), func(p string, d fs.DirEntry, err error) error {
			switch {
			case err != nil:
				return err
			case d.IsDir() && (d.Name() == "node_modules" || d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".")):
				return filepath.SkipDir
			case d.IsDir() || !strings.HasSuffix(p, "_test.go"):
				return nil
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			for _, m := range reTestFunc.FindAllStringSubmatch(string(b), -1) {
				tests[m[1]] = true
			}
			return nil
		})
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
	}
	return tests, nil
}

// stepPage is the page file of a step's group.
func stepPage(step string) string {
	for _, a := range limitAreas {
		if a.Step == step {
			return a.Page
		}
	}
	return ""
}

// checkPage holds a row's Page cell to exactly one Markdown link whose
// destination, resolved against dir (the record's repository directory), is the
// group's page, with no anchor or the row's own.
func checkPage(unit, cell, dir, page string) []string {
	want := limitsDir + page
	cell = strings.TrimSpace(cell)
	links := reMDLink.FindAllStringSubmatch(cell, -1)
	if len(links) != 1 || links[0][0] != cell {
		return []string{fmt.Sprintf("%s: page %q is not one Markdown link; want a link to %s", unit, cell, want)}
	}
	dest := links[0][2]
	u, err := url.Parse(dest)
	switch {
	case err != nil || u.Scheme != "" || u.Host != "" || u.RawQuery != "" || strings.HasPrefix(u.Path, "/"):
		return []string{fmt.Sprintf("%s: page link %q is not a relative link in the repository; want %s", unit, dest, want)}
	case path.Join(dir, u.Path) != want:
		return []string{fmt.Sprintf("%s: page link %q resolves to %s; want %s", unit, dest, path.Join(dir, u.Path), want)}
	case u.Fragment != "" && u.Fragment != unit:
		return []string{fmt.Sprintf("%s: page link %q names anchor %q; want none or %s", unit, dest, u.Fragment, unit)}
	}
	return nil
}

// checkSurface holds a row's Surface and Test cells to limitSurfaces and to the
// tests of the repository: a surfaced row states what the product shows, as its
// page does, and names every test that asserts it.
func checkSurface(unit, surface, test string, tests map[string]bool) []string {
	sf, has := limitSurfaces[unit]
	var problems []string
	switch {
	case !has && surface != pageTextOnly:
		return []string{fmt.Sprintf("%s: surface %q, but the row has no product surface (want %q)", unit, surface, pageTextOnly)}
	case !has:
		return nil
	case surface == pageTextOnly:
		return []string{fmt.Sprintf("%s: %q, but the product shows %s", unit, pageTextOnly, sf.Shows)}
	case surface != sf.Shows:
		problems = append(problems, fmt.Sprintf("%s: surface %q; want what the product shows, as the page states it: %q", unit, surface, sf.Shows))
	}
	named := map[string]bool{}
	for _, m := range reRunID.FindAllStringSubmatch(test, -1) {
		named[m[1]] = true
		if !tests[m[1]] {
			problems = append(problems, fmt.Sprintf("%s: test %s is not in the repository", unit, m[1]))
		}
	}
	for _, t := range sf.Tests {
		if !named[t] {
			problems = append(problems, fmt.Sprintf("%s: the Test column does not name %s, which asserts the surface", unit, t))
		}
	}
	return problems
}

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
// own platform, every row whose page link does not resolve from dir (the
// record's directory, relative to the repository) to its group's page, and
// every surface row whose surface or tests differ from limitSurfaces or whose
// tests are not in tests.
func checkExitTable(md, dir string, set PublicationSet, tests map[string]bool) []string {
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
		problems = append(problems, checkPage(unit, cells[exitColPage], dir, stepPage(row.Step))...)
		problems = append(problems, checkSurface(unit, cells[exitColSurface], cells[exitColTest], tests)...)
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
