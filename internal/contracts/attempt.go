package contracts

import "time"

// AttemptState is the lifecycle of one implementation attempt.
type AttemptState string

const (
	AttemptRunning AttemptState = "running"
	AttemptPassed  AttemptState = "passed"
	AttemptFailed  AttemptState = "failed"

	// AttemptErrored is infrastructure failure, not agent failure. Keeping
	// these separate matters: counting platform errors as agent failures
	// silently depresses every resolve rate measured in Milestone 2.
	AttemptErrored AttemptState = "errored"
)

// FailureReason explains a failed or errored attempt.
type FailureReason string

const (
	ReasonGateFailed    FailureReason = "gate_failed"
	ReasonStepLimit     FailureReason = "step_limit"
	ReasonTokenLimit    FailureReason = "token_limit"
	ReasonWallClock     FailureReason = "wall_clock"
	ReasonRepeatErrors  FailureReason = "repeat_errors"
	ReasonInvalidOutput FailureReason = "invalid_output"

	ReasonSandboxError  FailureReason = "sandbox_error"
	ReasonProviderError FailureReason = "provider_error"

	// ReasonCancelled records an attempt the owner cancelled mid-run. It is
	// a reason on an errored attempt rather than a fifth state: the attempt
	// did not fail on its own, and nothing about its lifecycle differs.
	ReasonCancelled FailureReason = "cancelled"

	// ReasonBudgetCap records an attempt whose model call a platform cap
	// (the feature request's or the month's) refused. The attempt did not
	// fail on its own, and calling it a provider error would be false.
	ReasonBudgetCap FailureReason = "budget_cap"

	// ReasonRefused records an attempt whose model declined the task. The
	// attempt is failed, not errored: the platform worked, and an errored
	// attempt would be retried automatically, which a refusal must not be.
	ReasonRefused FailureReason = "refused"
)

// Attempt is the durable record of one try at one task.
type Attempt struct {
	ID     string `json:"id"`
	TaskID string `json:"task_id"`

	// Ordinal distinguishes competing attempts at the same task.
	Ordinal int `json:"ordinal"`

	State  AttemptState  `json:"state"`
	Reason FailureReason `json:"reason,omitempty"`

	// RefusalCategory is the Response's, set only when Reason is
	// ReasonRefused.
	RefusalCategory string `json:"refusal_category,omitempty"`

	// Revision counts state changes. Compare-and-set updates match on it as
	// well as State, so a stale retry cannot re-apply itself (RL-13).
	Revision int `json:"revision"`

	Provenance Provenance `json:"provenance"`
	Usage      Usage      `json:"usage"`

	// ArtifactHash identifies the artifact (base commit plus diff) this
	// attempt produced. The push path refuses any artifact whose recomputed
	// hash does not match a passing gate result (FR-SEC27).
	ArtifactHash string `json:"artifact_hash,omitempty"`

	Report *CompletionReport `json:"report,omitempty"`

	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at,omitempty"`

	// SandboxReleasedAt is tracked separately from State because cleanup must
	// happen however the attempt ended — including cancellation. The orphan
	// reaper looks for attempts in a final state with this still unset (RL-3).
	SandboxReleasedAt time.Time `json:"sandbox_released_at,omitempty"`
}
