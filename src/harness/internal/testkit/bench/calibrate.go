package bench

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
)

// Runner is the machine a budget file was calibrated on (e2e-scenarios.md,
// "Budget calibration is metadata, not a result"): the reference runner's
// label, the system, and its CPU model and frequency governor.
type Runner struct {
	Label    string `json:"label"`
	OS       string `json:"os"`
	Arch     string `json:"arch"`
	CPU      string `json:"cpu"`
	Governor string `json:"governor"`
}

// Metric is one measured quantity of a run with every raw sample in run
// order; it is judged on their median. Tolerance is the fraction of its
// budget a later run may exceed the budget by.
type Metric struct {
	Name      string    `json:"name"`
	Unit      string    `json:"unit"`
	Samples   []float64 `json:"samples"`
	Tolerance float64   `json:"tolerance"`
}

// Median is the middle sample (the upper middle of an even count).
func (m Metric) Median() float64 {
	s := slices.Clone(m.Samples)
	slices.Sort(s)
	return s[len(s)/2]
}

// Budgeted is one budget of a budget file: the calibration run's median of
// the metric, with its raw samples.
type Budgeted struct {
	Metric
	Budget float64 `json:"budget"`
}

// Limit is the most a checked run's median may be.
func (b Budgeted) Limit() float64 { return b.Budget * (1 + b.Tolerance) }

// Calibration is a budget file (DH-E-UICONV-7, DH-E-WEBAPP-6): the first run
// on a runner writes it, and later runs on that runner are checked against
// it. Run is the calibration run's id and Build the identity of the binary it
// measured; a run's own record has the same shape.
type Calibration struct {
	Scenario string     `json:"scenario"`
	Run      string     `json:"run"`
	Build    string     `json:"build"`
	Workload string     `json:"workload"`
	Runner   Runner     `json:"runner"`
	Budgets  []Budgeted `json:"budgets"`
}

// Calibrate is the budget file of a run that found none: every metric's
// median becomes its budget. A metric without samples, with a negative or
// non-finite value or tolerance, or named twice is refused.
func Calibrate(scenario, run, build, workload string, runner Runner, ms []Metric) (Calibration, error) {
	c := Calibration{Scenario: scenario, Run: run, Build: build, Workload: workload, Runner: runner}
	if scenario == "" || run == "" || build == "" || workload == "" {
		return Calibration{}, errors.New("bench: a calibration names its scenario, run, build and workload")
	}
	seen := map[string]bool{}
	for _, m := range ms {
		if err := m.check(); err != nil {
			return Calibration{}, err
		}
		if seen[m.Name] {
			return Calibration{}, fmt.Errorf("bench: metric %q measured twice", m.Name)
		}
		seen[m.Name] = true
		m.Samples = slices.Clone(m.Samples)
		c.Budgets = append(c.Budgets, Budgeted{Metric: m, Budget: m.Median()})
	}
	if len(c.Budgets) == 0 {
		return Calibration{}, errors.New("bench: a calibration holds at least one metric")
	}
	return c, nil
}

func (m Metric) check() error {
	if m.Name == "" || len(m.Samples) == 0 {
		return fmt.Errorf("bench: metric %q has no samples", m.Name)
	}
	for _, v := range append([]float64{m.Tolerance}, m.Samples...) {
		if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			return fmt.Errorf("bench: metric %q holds %v; want finite values of 0 or more", m.Name, v)
		}
	}
	return nil
}

// Over is a metric a checked run exceeded by more than its tolerance.
type Over struct {
	Budgeted
	Measured float64
}

func (o Over) String() string {
	return fmt.Sprintf("%s measured %.6g %s, over its budget %.6g %s (limit %.6g with tolerance %.0f%%)",
		o.Name, o.Measured, o.Unit, o.Budget, o.Unit, o.Limit(), o.Tolerance*100)
}

// Check judges a later run's metrics against c. It is an error to check a
// run of another scenario, workload or runner, or one that did not measure
// every budgeted metric; otherwise every metric whose median is above its
// limit is returned.
func (c Calibration) Check(scenario, workload string, runner Runner, ms []Metric) ([]Over, error) {
	if scenario != c.Scenario || workload != c.Workload {
		return nil, fmt.Errorf("bench: the budgets of run %s are %s on workload %.12s, not %s on %.12s", c.Run, c.Scenario, c.Workload, scenario, workload)
	}
	if runner != c.Runner {
		return nil, fmt.Errorf("bench: the budgets of run %s were calibrated on %+v, not on %+v", c.Run, c.Runner, runner)
	}
	var over []Over
	for _, b := range c.Budgets {
		i := slices.IndexFunc(ms, func(m Metric) bool { return m.Name == b.Name })
		if i < 0 {
			return nil, fmt.Errorf("bench: the run did not measure %q, budgeted by run %s", b.Name, c.Run)
		}
		if err := ms[i].check(); err != nil {
			return nil, err
		}
		if v := ms[i].Median(); v > b.Limit() {
			over = append(over, Over{Budgeted: b, Measured: v})
		}
	}
	return over, nil
}

// Lines are the report lines of c: one per metric with its raw samples.
func (c Calibration) Lines() []string {
	out := make([]string, 0, len(c.Budgets))
	for _, b := range c.Budgets {
		parts := make([]string, len(b.Samples))
		for i, s := range b.Samples {
			parts[i] = fmt.Sprintf("%.6g", s)
		}
		out = append(out, fmt.Sprintf("%s %s samples=[%s] median=%.6g tolerance=%.0f%%", c.Scenario, b.Name, strings.Join(parts, " "), b.Budget, b.Tolerance*100))
	}
	return out
}

// Write writes c to path as indented JSON.
func (c Calibration) Write(path string) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o600)
}

// LoadCalibration reads the budget file at path; ok is false when there is
// none, so the run calibrates.
func LoadCalibration(path string) (c Calibration, ok bool, err error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Calibration{}, false, nil
	}
	if err != nil {
		return Calibration{}, false, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return Calibration{}, false, fmt.Errorf("bench: budget file %s: %w", path, err)
	}
	if len(c.Budgets) == 0 || c.Run == "" {
		return Calibration{}, false, fmt.Errorf("bench: budget file %s holds no calibration", path)
	}
	return c, true, nil
}
