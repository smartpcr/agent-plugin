package publish

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// S46Stage is the stage record the release job writes its wheels into.
const S46Stage = "DH-S-46"

// Options are the inputs of the release job's publish command.
type Options struct {
	Root    string // the release checkout
	Version string // X.Y.Z[-pre]
	Commit  string // the release commit: HEAD of Root and the commit vVersion points at
	Dist    string // GoReleaser's dist directory, built from Root
	Out     string // where the candidate is written
}

// Notices are the RequiredNotices of the release checkout at root.
func Notices(root string) []string {
	return []string{filepath.Join(root, "LICENSE"), filepath.Join(root, "src", "harness", "THIRD_PARTY_NOTICES.md")}
}

// Admitted is a release Admit has admitted: its options, the acceptance wheels its
// DH-S-39 record lists, which the release wheels are paired with, and the provenance
// check Run repeats before publishing. Only Admit makes one; the zero value publishes
// nothing.
type Admitted struct {
	Options
	Acceptance []WheelRecord
	provenance func(context.Context) error
}

// RunRelease is the publish command of the release job (46.4): Admit, then Release
// of the admitted options. The publish command builds Dist between the two, so a
// refused release never builds.
func (s Step) RunRelease(ctx context.Context, o Options, vuln func(context.Context) VulnResult) (*Candidate, error) {
	a, err := s.Admit(ctx, o)
	if err != nil {
		return nil, err
	}
	return s.Release(ctx, a, vuln)
}

// Admit is the admission of the release, which comes before any build: Root must be
// a clean checkout of Commit, the tag vVersion must point at Commit, and the DH-S-39
// record committed at Commit must admit the wheels (ReadProvenance) and list the
// acceptance wheels the release wheels are paired with. Dist is not read.
func (s Step) Admit(ctx context.Context, o Options) (Admitted, error) {
	if err := checkCheckout(o.Root, o.Commit); err != nil {
		return Admitted{}, err
	}
	tag := Tag(o.Version)
	if at, ok, err := s.Client.TagCommit(ctx, tag); err != nil {
		return Admitted{}, fmt.Errorf("release tag %s: %w", tag, err)
	} else if !ok || at != o.Commit {
		return Admitted{}, fmt.Errorf("release tag %s points at %q, not the release commit %s", tag, at, o.Commit)
	}
	if s.Provenance == nil {
		s.Provenance = func(context.Context) error {
			p, err := ReadProvenance(o.Root, o.Commit)
			if err != nil {
				return err
			}
			return p.Check()
		}
	}
	if err := s.Provenance(ctx); err != nil {
		return Admitted{}, fmt.Errorf("%s not built: %w", tag, err)
	}
	s39, err := ReadRecordAt(o.Root, o.Commit, acceptance.S39Stage, AcceptanceWheelsHeading)
	if err != nil {
		return Admitted{}, err
	}
	acc, bad := AcceptanceWheels(s39)
	if len(acc) == 0 {
		bad = append(bad, fmt.Sprintf("%s lists no acceptance wheel (M4-C-12)", s39.Path))
	}
	if len(bad) > 0 {
		return Admitted{}, fmt.Errorf("%s not built: %s", tag, strings.Join(bad, "; "))
	}
	return Admitted{Options: o, Acceptance: acc, provenance: s.Provenance}, nil
}

// Release publishes an admitted release from its built Dist: Root must still be a
// clean checkout of Commit, since the wheels are built from it after the build ran
// there. Then vuln runs, the step prepares and publishes the candidate (Run), and the
// release wheels are written beside the acceptance wheels into the DH-S-46 record of
// Root (RecordWheels), for the PR that ticks 46.4.
func (s Step) Release(ctx context.Context, a Admitted, vuln func(context.Context) VulnResult) (*Candidate, error) {
	o, tag := a.Options, Tag(a.Version)
	if err := checkCheckout(o.Root, o.Commit); err != nil {
		return nil, fmt.Errorf("%s not published: after the build: %w", tag, err)
	}
	s.Provenance = a.provenance
	c, err := s.Run(ctx, Plan{Version: o.Version, Commit: o.Commit, Dist: o.Dist, Out: o.Out, Notices: Notices(o.Root), Vuln: vuln(ctx), Acceptance: a.Acceptance})
	if err != nil {
		return c, err
	}
	s46 := filepath.Join(o.Root, filepath.FromSlash(closure.RecordPath(Story, S46Stage)))
	if err := RecordWheels(s46, c.WheelPairs); err != nil {
		return c, fmt.Errorf("%s published, but its wheels are not recorded: %w", tag, err)
	}
	s.logf("recorded %d release wheels in %s; commit it with the 46.4 row", len(c.WheelPairs), s46)
	return c, nil
}

// checkCheckout refuses a root whose HEAD is not commit, whose tracked files differ
// from it, or which holds an untracked file, or an ignored Python source under
// src/sdk/python that the wheel tool would pack, so every binary and wheel is built
// from the release commit alone.
func checkCheckout(root, commit string) error {
	head, err := git(root, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if head = strings.TrimSpace(head); head != commit {
		return fmt.Errorf("the checkout %s is at %s, not the release commit %s", root, head, commit)
	}
	dirty, err := git(root, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return err
	}
	ignored, err := git(root, "ls-files", "--others", "--ignored", "--exclude-standard", "--", "src/sdk/python/*.py")
	if err != nil {
		return err
	}
	if dirty = strings.TrimSpace(dirty + "\n" + ignored); dirty != "" {
		return fmt.Errorf("the checkout %s has changes or files over the release commit, so its build is not the commit's:\n%s", root, dirty)
	}
	return nil
}

// RetireDraft is the retire-draft command: RetireAcceptanceDraft over the DH-S-39 and
// DH-S-46 records committed at HEAD of root, never the working tree.
func (s Step) RetireDraft(ctx context.Context, root, version, draft string) error {
	head, err := git(root, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	head = strings.TrimSpace(head)
	s39, err39 := ReadRecordAt(root, head, acceptance.S39Stage, AcceptanceWheelsHeading)
	s46, err46 := ReadRecordAt(root, head, S46Stage, ReleaseWheelsHeading)
	if err := errors.Join(err39, err46); err != nil {
		return fmt.Errorf("draft %s kept: %w", draft, err)
	}
	return s.RetireAcceptanceDraft(ctx, Tag(version), draft, s39, s46)
}
