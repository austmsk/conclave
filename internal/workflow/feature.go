package workflow

import (
	"errors"
	"fmt"
	"strconv"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/log"
	"go.temporal.io/sdk/workflow"

	"github.com/austmsk/conclave/internal/activity"
	"github.com/austmsk/conclave/internal/contracts"
	"github.com/austmsk/conclave/internal/github"
	"github.com/austmsk/conclave/internal/store"
)

// errStopped ends a phase whose problem has been routed: the feature
// request is in needs_attention or cancelled, and the workflow waits or
// ends.
var errStopped = errors.New("feature request stopped")

// versionCommands gates ticket 8b's changes (decision 0012): the replies,
// the audit rows, the status comment and /continue. A run started before 8b
// reads DefaultVersion and keeps ticket 8's behaviour, so its history
// still replays; a new run reads version 1.
const versionCommands = "commands-8b"

// FeatureWorkflow runs one issue: analyze it into a plan, post the plan,
// wait for /approve, run the task as a child workflow, and deliver it as
// a pull request, ending delivered once the repository's CI passes. Every
// problem routes the feature request to needs_attention with a reason,
// never to an automatic failed status; the workflow then waits for the
// owner. /continue continues in the phase the feature request left, after a
// cap check; /cancel, or the workflow's own cancellation, moves it to
// cancelled after the child has released its sandbox. Every owner command
// is answered and audited, and one status comment on the issue follows
// every move.
//
// It returns nil when the feature request reaches cancelled through
// /cancel, and the cancellation when Temporal cancelled it.
func FeatureWorkflow(ctx workflow.Context, in FeatureInput) error {
	f := &featureRun{
		in:    in,
		log:   workflow.GetLogger(ctx),
		actor: store.ActorWorkflow(workflow.GetInfo(ctx).WorkflowExecution.ID),
		st:    Status{Status: contracts.FeaturePlanning},
		v8b:   workflow.GetVersion(ctx, versionCommands, workflow.DefaultVersion, 1) == 1,
	}
	f.v9 = workflow.GetVersion(ctx, versionDelivery, workflow.DefaultVersion, 1) == 1
	f.v10 = workflow.GetVersion(ctx, versionAlerts, workflow.DefaultVersion, 1) == 1
	if err := workflow.SetQueryHandler(ctx, QueryStatus, func() (Status, error) { return f.st, nil }); err != nil {
		return err
	}
	f.listen(ctx)
	f.startResponder(ctx)
	defer f.sweep(ctx)

	err := f.run(ctx, f.planSteps())
	for err == nil {
		var steps []step
		if steps, err = f.awaitOwner(ctx); steps == nil {
			break
		}
		err = f.run(ctx, steps)
	}
	if ctx.Err() != nil {
		f.closeAfterWorkflowCancel(ctx)
		f.drain(ctx)
		return ctx.Err()
	}
	f.drain(ctx)
	if errors.Is(err, errStopped) {
		return nil
	}
	return err
}

// step is one phase of the run. A step that does not apply in the
// current status returns nil and does nothing, so a list of steps can be
// entered again from its start.
type step func(workflow.Context) error

// featureRun is one FeatureWorkflow in progress. Its fields are read by
// the signal handlers and the status query.
type featureRun struct {
	in    FeatureInput
	log   log.Logger
	actor string
	// v8b is set for a run started under ticket 8b's code, v9 for one
	// started under ticket 9's, which delivers a pull request, and v10
	// for one started under ticket 10a's, which raises alerts.
	v8b bool
	v9  bool
	v10 bool

	st      Status
	frRev   int
	planRev int
	// ordinal is the first attempt ordinal of the next task run: 1, or
	// one past the highest after a /continue.
	ordinal int
	// lastTask is the task's passed result, kept so a /continue after a
	// failed delivery delivers it again rather than run a new attempt.
	lastTask *TaskResult

	approval *github.CommandSignal
	cancel   *github.CommandSignal
	retries  []github.CommandSignal

	// outbox holds the responses the responder has yet to send; closing
	// asks it to stop once the outbox is empty, and responderDone is set
	// when it has.
	outbox        []outboxItem
	closing       bool
	responderDone bool
}

// planSteps are the steps from analysis: the whole run, and the resumption
// of one that stopped in planning, which waits for /approve again.
func (f *featureRun) planSteps() []step {
	return []step{f.analyze, f.awaitApproval, f.approve, f.execute}
}

// run takes the feature request through steps to the point where it
// waits: needs_attention after delivery or a problem. It returns
// errStopped once the feature request is cancelled.
func (f *featureRun) run(ctx workflow.Context, steps []step) error {
	for _, step := range steps {
		if err := step(ctx); err != nil {
			return f.handle(ctx, err)
		}
		if f.cancel != nil {
			return f.closeCancelled(ctx)
		}
	}
	return nil
}

// handle routes a step's error. A cancellation is left to the caller,
// errStopped passes through, and anything else moves the feature request
// to needs_attention with reason error.
func (f *featureRun) handle(ctx workflow.Context, err error) error {
	switch {
	case ctx.Err() != nil, errors.Is(err, errStopped):
		return err
	case f.cancel != nil:
		return f.closeCancelled(ctx)
	}
	f.log.Error("feature workflow step failed", "status", string(f.st.Status), "error", err)
	f.needsAttention(ctx, activity.FeatureReason(activity.ReasonError, errorDetail(err)))
	return nil
}

// analyze records the feature request and its plan, moves it to
// awaiting_approval, and posts the plan comment, so /approve is never
// blind. An issue that cannot be planned stops in needs_attention.
func (f *featureRun) analyze(ctx workflow.Context) error {
	actx := smallOptions(ctx)
	var res activity.AnalyzeResult
	err := workflow.ExecuteActivity(actx, acts.Analyze, activity.AnalyzeInput{
		WorkflowID: f.in.Start.WorkflowID, Repo: f.in.Start.Repo, Issue: f.in.Start.Issue,
	}).Get(ctx, &res)
	if err != nil {
		return err
	}
	f.st.FeatureRequestID, f.st.PlanID = res.FeatureRequestID, res.PlanID
	f.st.Status, f.frRev, f.planRev = res.Status, res.Revision, res.PlanRevision
	if res.Status != contracts.FeaturePlanning {
		f.log.Warn("feature request is past planning; the workflow does not drive it", "status", string(res.Status))
		return errStopped
	}
	if res.Problem != "" {
		f.needsAttention(ctx, activity.FeatureReason(activity.ReasonError, res.Problem))
		return nil
	}
	if err := f.transition(ctx, contracts.FeatureAwaitingApproval, ""); err != nil {
		return err
	}
	return workflow.ExecuteActivity(actx, acts.PostPlanComment, activity.PlanCommentInput{
		Repo: f.in.Start.Repo, Issue: f.in.Start.Issue.Number, PlanID: res.PlanID,
	}).Get(ctx, nil)
}

// awaitApproval waits, with no timeout, for /approve or /cancel. The
// wait costs nothing while it lasts: the workflow holds no timer and no
// worker slot.
func (f *featureRun) awaitApproval(ctx workflow.Context) error {
	if f.st.Status != contracts.FeatureAwaitingApproval {
		return nil
	}
	return workflow.Await(ctx, func() bool { return f.approval != nil || f.cancel != nil })
}

// approve pins the base commit and moves the feature request to
// executing, in one activity.
func (f *featureRun) approve(ctx workflow.Context) error {
	if f.approval == nil || f.cancel != nil {
		return nil
	}
	var res activity.ApproveResult
	err := workflow.ExecuteActivity(smallOptions(ctx), acts.Approve, activity.ApproveInput{
		Repo: f.in.Start.Repo, FeatureRequestID: f.st.FeatureRequestID, FeatureRevision: f.frRev,
		PlanID: f.st.PlanID, PlanRevision: f.planRev, Actor: store.ActorGitHub(f.approval.ActorID),
	}).Get(ctx, &res)
	if err != nil {
		return err
	}
	f.st.Status, f.st.BaseSHA, f.frRev, f.planRev = contracts.FeatureExecuting, res.BaseSHA, res.FeatureRevision, res.PlanRevision
	return nil
}

// execute creates the task, runs it as a child workflow, and routes its
// result.
func (f *featureRun) execute(ctx workflow.Context) error {
	if f.st.Status != contracts.FeatureExecuting {
		return nil
	}
	var task activity.TaskRef
	if err := workflow.ExecuteActivity(smallOptions(ctx), acts.CreateTask, f.st.PlanID).Get(ctx, &task); err != nil {
		return err
	}
	f.st.TaskID, f.ordinal = task.TaskID, 1
	return f.runAndRoute(ctx)
}

// runAndRoute runs the task from f.ordinal and routes its result.
func (f *featureRun) runAndRoute(ctx workflow.Context) error {
	res, err := f.runTask(ctx)
	if err != nil || f.cancel != nil {
		return err
	}
	return f.routeTask(ctx, res)
}

// resumeExecute continues a feature request that stopped in executing:
// a passed task whose delivery stopped is delivered again; otherwise the
// task is reopened and runs from the next ordinal, keeping every earlier
// attempt and its cost. A task never created is created.
func (f *featureRun) resumeExecute(ctx workflow.Context) error {
	if f.lastTask != nil {
		return f.deliver(ctx, *f.lastTask)
	}
	if f.st.TaskID == "" {
		return f.execute(ctx)
	}
	var res activity.ResumeTaskResult
	err := workflow.ExecuteActivity(smallOptions(ctx), acts.ResumeTask, activity.ResumeTaskInput{
		TaskID: f.st.TaskID, Actor: f.actor,
	}).Get(ctx, &res)
	if err != nil {
		return err
	}
	f.ordinal = res.Ordinal
	return f.runAndRoute(ctx)
}

// runTask runs the child and waits for it, or for /cancel, which cancels
// the child. The child is awaited on a context that survives
// cancellation, so the feature request is not closed until the child has
// recorded its attempt and released its sandbox.
func (f *featureRun) runTask(ctx workflow.Context) (TaskResult, error) {
	childCtx, cancelChild := workflow.WithCancel(ctx)
	childCtx = workflow.WithChildOptions(childCtx, workflow.ChildWorkflowOptions{
		WorkflowID:          f.childID(),
		ParentClosePolicy:   enumspb.PARENT_CLOSE_POLICY_TERMINATE,
		WaitForCancellation: true,
	})
	fut := workflow.ExecuteChildWorkflow(childCtx, TaskWorkflow, TaskInput{
		TaskID: f.st.TaskID, Ordinal: f.ordinal, BaseSHA: f.st.BaseSHA, RepoFullName: f.in.Start.Repo.FullName, Role: contracts.RoleImplementer,
	})
	var res TaskResult
	var childErr error
	done := false
	waitCtx, _ := workflow.NewDisconnectedContext(ctx)
	workflow.Go(waitCtx, func(gctx workflow.Context) {
		childErr = fut.Get(gctx, &res)
		done = true
	})
	err := workflow.Await(ctx, func() bool { return done || f.cancel != nil })
	if !done {
		cancelChild()
		_ = workflow.Await(waitCtx, func() bool { return done })
	}
	if err != nil {
		return res, err
	}
	if childErr != nil && f.cancel == nil {
		return res, childErr
	}
	return res, nil
}

// childID is the task workflow's ID. The first run keeps ticket 8's ID,
// so its history replays; a run resumed by /continue adds the ordinal it
// starts from, so it never collides with the closed run before it.
func (f *featureRun) childID() string {
	id := f.in.Start.WorkflowID + "/task/" + f.st.TaskID
	if f.ordinal > 1 {
		id += "/" + strconv.Itoa(f.ordinal)
	}
	return id
}

// failedReason is the feature request's reason for a failed task. Only a
// refusal says more than that the attempt failed.
func failedReason(res TaskResult) string {
	if res.Reason == contracts.ReasonRefused {
		return activity.RefusedReason(res.RefusalCategory)
	}
	return activity.ReasonAttemptFailed
}

// routeTask moves the feature request on from a finished task: a passed
// task is delivered, and anything else stops in needs_attention with its
// reason.
func (f *featureRun) routeTask(ctx workflow.Context, res TaskResult) error {
	switch res.Outcome {
	case TaskPassed:
		f.lastTask = &res
		return f.deliver(ctx, res)
	case TaskFailed:
		f.needsAttention(ctx, failedReason(res))
	case TaskBudgetCap:
		f.needsAttention(ctx, activity.FeatureReason(activity.ReasonBudgetCap, string(res.BudgetKind)))
	default:
		detail := res.Detail
		if detail == "" {
			detail = "attempts errored: " + string(res.Reason)
		}
		f.needsAttention(ctx, activity.FeatureReason(activity.ReasonError, detail))
	}
	return nil
}

// awaitOwner is the needs_attention wait, for /continue or /cancel. It also
// holds a feature request whose move to needs_attention failed, so the
// workflow never ends with the record open; /continue is not valid there, so
// only /cancel ends that wait. Only a terminal feature request has
// nothing to wait for. It returns the steps a /continue resumes with, or nil
// steps when the run is over: closed, cancelled, or terminal.
func (f *featureRun) awaitOwner(ctx workflow.Context) ([]step, error) {
	for {
		if !f.st.Status.CanMoveTo(contracts.FeatureCancelled) {
			return nil, nil
		}
		if err := workflow.Await(ctx, func() bool { return f.cancel != nil || len(f.retries) > 0 }); err != nil {
			return nil, err
		}
		if f.cancel != nil {
			return nil, f.closeCancelled(ctx)
		}
		sig := f.retries[0]
		f.retries = f.retries[1:]
		if steps := f.retry(ctx, sig); steps != nil {
			return steps, nil
		}
	}
}

// needsAttention makes the compare-and-set move to needs_attention with
// reason; transitionAs records the phase it left, which /continue returns
// to. awaiting_approval cannot move to needs_attention, so it steps
// back to planning first: the plan is unapproved, and /continue must not
// skip /approve (FR-S5). If the move itself fails for good, the workflow
// logs it and waits all the same: it must not fail.
func (f *featureRun) needsAttention(ctx workflow.Context, reason string) {
	if f.st.Status == contracts.FeatureAwaitingApproval {
		if err := f.transition(ctx, contracts.FeaturePlanning, ""); err != nil {
			f.log.Error("stepping back to planning before needs_attention", "error", err)
		}
	}
	if err := f.transition(ctx, contracts.FeatureNeedsAttention, reason); err != nil {
		f.log.Error("moving feature request to needs_attention", "reason", reason, "error", err)
		return
	}
	f.raiseAlert(ctx, reason)
}

// closeCancelled closes the feature request after /cancel. If closing
// fails for good, nothing is reported cancelled that Postgres does not
// hold: the workflow logs the failure and waits for another /cancel to
// try again, as needsAttention waits, so it never ends with the record
// open.
func (f *featureRun) closeCancelled(ctx workflow.Context) error {
	for {
		err := f.closeTaskAndFeature(ctx)
		if err == nil {
			return errStopped
		}
		f.log.Error("closing the cancelled feature request failed; waiting for another /cancel", "status", string(f.st.Status), "error", err)
		f.cancel = nil
		if err := f.awaitAnotherCancel(ctx); err != nil {
			return err
		}
	}
}

// awaitAnotherCancel waits for the /cancel that retries a failed close.
// The status still allows /continue, so one may be queued meanwhile; the
// cancel the owner already sent takes precedence, and each such /continue
// is answered and refused as it arrives rather than left unread.
func (f *featureRun) awaitAnotherCancel(ctx workflow.Context) error {
	for f.cancel == nil {
		if err := workflow.Await(ctx, func() bool { return f.cancel != nil || len(f.retries) > 0 }); err != nil {
			return err
		}
		f.refuseRetriesForCancel()
	}
	return nil
}

// closeAfterWorkflowCancel closes the feature request after Temporal
// cancelled the workflow, on a disconnected context. The signal receivers
// have stopped with the workflow's context, so there is no /cancel to
// wait for: a failure is logged, and the status keeps what Postgres holds.
func (f *featureRun) closeAfterWorkflowCancel(ctx workflow.Context) {
	if err := f.closeTaskAndFeature(cleanupContext(ctx)); err != nil {
		f.log.Error("closing the feature request after the workflow was cancelled", "status", string(f.st.Status), "error", err)
	}
}

// closeTaskAndFeature cancels the task, if there is one, and then moves
// the feature request to cancelled. The feature request is not closed
// over a task that is still open.
func (f *featureRun) closeTaskAndFeature(ctx workflow.Context) error {
	if f.st.FeatureRequestID == "" || f.st.Status == contracts.FeatureCancelled {
		return nil
	}
	if f.st.TaskID != "" {
		if err := workflow.ExecuteActivity(smallOptions(ctx), acts.CancelTask, activity.CancelTaskInput{
			TaskID: f.st.TaskID, Actor: f.cancelActor(),
		}).Get(ctx, nil); err != nil {
			return fmt.Errorf("cancelling task %s: %w", f.st.TaskID, err)
		}
	}
	if err := f.transitionAs(ctx, contracts.FeatureCancelled, "", f.cancelActor()); err != nil {
		return fmt.Errorf("moving feature request %s to cancelled: %w", f.st.FeatureRequestID, err)
	}
	return nil
}

// cancelActor attributes a cancellation to the owner who sent /cancel,
// or to the workflow when Temporal cancelled it.
func (f *featureRun) cancelActor() string {
	if f.cancel != nil {
		return store.ActorGitHub(f.cancel.ActorID)
	}
	return f.actor
}

// transition makes one compare-and-set change of the feature request as
// the workflow.
func (f *featureRun) transition(ctx workflow.Context, to contracts.FeatureRequestStatus, reason string) error {
	return f.transitionAs(ctx, to, reason, f.actor)
}

// transitionAs makes the change as actor. It records, for the status
// query and the status comment, the reason and the phase left when the
// move is to needs_attention, and clears them on any other move; then it
// queues a refresh of the status comment, so the comment follows every
// move (FR-S12).
func (f *featureRun) transitionAs(ctx workflow.Context, to contracts.FeatureRequestStatus, reason, actor string) error {
	var rev int
	err := workflow.ExecuteActivity(smallOptions(ctx), acts.Transition, activity.TransitionInput{
		Kind: contracts.EntityFeatureRequest, ID: f.st.FeatureRequestID, From: string(f.st.Status), To: string(to),
		Revision: f.frRev, Reason: reason, Actor: actor,
	}).Get(ctx, &rev)
	if err != nil {
		return err
	}
	if to == contracts.FeatureNeedsAttention {
		f.st.PhaseLeft, f.st.Reason = f.st.Status, reason
	} else {
		f.st.PhaseLeft, f.st.Reason = "", ""
	}
	f.st.Status, f.frRev = to, rev
	f.refreshStatus(f.view())
	return nil
}

// sweep releases, from a disconnected context, every sandbox of the
// feature request still recorded and unreleased as the workflow ends: a
// net behind each attempt's own release.
func (f *featureRun) sweep(ctx workflow.Context) {
	if f.st.FeatureRequestID == "" {
		return
	}
	cctx := cleanupContext(ctx)
	if err := workflow.ExecuteActivity(cctx, acts.ReleaseFeatureSandboxes, f.st.FeatureRequestID).Get(cctx, nil); err != nil {
		f.log.Error("sweeping feature request sandboxes", "error", err)
	}
}
