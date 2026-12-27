package autoreview

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Risk is the reviewer's rating of a call.
type Risk string

// The risks.
const (
	RiskLow    Risk = "low"
	RiskMedium Risk = "medium"
	RiskHigh   Risk = "high"
)

// Verdict is what a review settled for its call.
type Verdict string

// The verdicts.
const (
	VerdictAllow Verdict = "allow"
	VerdictDeny  Verdict = "deny"
)

// answer is the reviewer's one JSON object.
type answer struct {
	Risk     Risk
	Decision Verdict
	Reason   string
}

// valid is the closed verdict table: low allows, high denies, medium either.
func (a answer) valid() error {
	switch {
	case strings.TrimSpace(a.Reason) == "":
		return errors.New("the reason is empty")
	case a.Risk == RiskLow && a.Decision == VerdictAllow,
		a.Risk == RiskMedium && (a.Decision == VerdictAllow || a.Decision == VerdictDeny),
		a.Risk == RiskHigh && a.Decision == VerdictDeny:
		return nil
	}
	return fmt.Errorf("risk %q with decision %q is no verdict", a.Risk, a.Decision)
}

// parseAnswer reads exactly one JSON object with the string members risk,
// decision and reason, each once, and nothing around it. json.Unmarshal would
// take a repeated or differently cased name, so the tokens are walked.
func parseAnswer(text string) (answer, error) {
	d := json.NewDecoder(strings.NewReader(text))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return answer{}, errors.New("the answer is not one JSON object")
	}
	got := map[string]string{}
	for d.More() {
		k, err := d.Token()
		if err != nil {
			return answer{}, errors.New("the answer is not valid JSON")
		}
		name, _ := k.(string)
		if name != "risk" && name != "decision" && name != "reason" {
			return answer{}, fmt.Errorf("the answer has the member %q", name)
		}
		if _, dup := got[name]; dup {
			return answer{}, fmt.Errorf("the answer repeats the member %q", name)
		}
		v, err := d.Token()
		if err != nil {
			return answer{}, errors.New("the answer is not valid JSON")
		}
		s, ok := v.(string)
		if !ok {
			return answer{}, fmt.Errorf("the member %q is not a string", name)
		}
		got[name] = s
	}
	if _, err := d.Token(); err != nil {
		return answer{}, errors.New("the answer is not valid JSON")
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return answer{}, errors.New("the answer has text after its object")
	}
	a := answer{Risk: Risk(got["risk"]), Decision: Verdict(got["decision"]), Reason: got["reason"]}
	return a, a.valid()
}
