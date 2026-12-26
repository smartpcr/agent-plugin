// Package subagent is the delegation seam (DH-D-SUBAGENT-1): any component
// delegates a task to a child agent through Runtime.Start, and every child has
// exactly one owner, the component that started it. The child's activation is
// a fiber under that owner holding the child's agent handle, so the owner's
// unload stops the child's turn, tears the agent down (agent-loop.md §6.3, T1
// to T8) and settles its result before the owner's Wait returns.
//
// This is the local, in-process manager of subagent-team.md §6.2 at its
// lifecycle points A1 admit, A2 reserve, A3 record, A4 materialise, A5
// accept, A6 publish, and S1 to S7 from close to deliver. The lineage ledger
// (DH-D-SUBAGENT-2) is kept in the tree root's log: subagent/started at A3,
// flushed before the child session exists, and subagent/settled at S5,
// flushed (retried until durable) before the run frees its slot and
// delivers; the delegation fold (LedgerView, registered in the process's fold
// registry) reads it back, and a root created or resumed after a restart
// closes the runs a dead host left open as interrupted. The lineage (the
// creator's depth, the walk to the root) is read from the session service,
// which the manager requires; a read that fails refuses the start. A fresh
// child whose
// start fails before A6 is deleted with its run. The tree bounds
// (DH-D-SUBAGENT-3, Config) refuse a start past the fan-out, depth or
// total-work limit at once, never queued. A child run in this process is an
// agent; a child run as another process (DH-D-SUBAGENT-7) is a Spec.Runner's,
// whose process the run's activation fiber owns as it owns an agent: the
// owner's unload stops it through the stop ladder (package external) and its
// outcome is settled into subagent/settled like a local child's (runner.go).
// Such a child takes no message while it runs.
//
// Children (DH-D-SUBAGENT-4): Spec.Provider prepares a child fresh or forked
// from its creator's last completed turn (package local). Every child of a
// creator is bound Via it in the interaction registry and capped at its
// creator's sandbox mode in the resolver (sandbox.Capper), so no policy wider
// than that is issued for it; without both services such a child is refused
// at A1 (boundary.go). A child starts in its creator's working directory as
// of its admission (A2) and, given no Spec.Model, on its creator's current
// model route; a fork records that route as its selection after the
// inherited prefix. A run started with Spec.Notify keeps its creator
// resident until it settles and wakes it with the notice (S7). Spec.TimeLimit
// stops a run past its limit with cause budget. A settlement a manager
// unloading (its component's lifetime ended) could not make durable is
// released marked so (Result's error).
//
// The settle-order golden (DH-T-SUBAGENT-3) covers natural end, dispose,
// owner teardown, an interrupt of the child's turn and a time limit
// (TestSettleOrderGolden, TestSettledNotDurableHoldsTheResult).
//
// A1 refuses a spec its provider's declared Capabilities cannot serve
// (CodeUnsupported, nothing created) and compiles Spec.OutputSchema; a child
// whose completed answer is outside the schema is sent one repair message
// (SourceRepair) and a second invalid answer settles StopError at S3
// (TestCapabilityAndOutputSchema).
//
// Isolation (DH-D-SUBAGENT-10, isolation.go): a Spec.Isolation of worktree is
// refused at A1 where no worktree can be made. At A4 the worktree seam makes a
// branch and a checkout, an effect of the activation fiber, and the child, local
// or external, starts there; subagent/settled names both and what was kept.
// Nothing is merged. The child runs at workspace-write at most, also under a
// full-access creator, and may write its checkout and the repository's Git
// directory only: a local child and its own children are held to them in the
// resolver (sandbox.Confiner), so no configured root reaches it, and an external
// child is started with them. On Windows, where a root nobody granted is refused,
// an external child gets its checkout alone, so there it edits and cannot commit.
// A follow-up, once admitted at A2 and so with the child's last run settled, takes
// over the checkout that run left, if Git confirms it is still that run's checkout
// on that branch and no other session has come to it (refused otherwise, with
// nothing recorded), and releases it anew when it settles. An owner that leaves
// while the worktree is made settles the run with it, once it is released. A release
// that fails settles with CleanupFailed; keeping a dirty checkout is no failure.
package subagent
