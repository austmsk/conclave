package activity

import (
	"maps"
	"testing"

	"github.com/austmsk/conclave/internal/contracts"
	"github.com/austmsk/conclave/internal/llm"
	"github.com/austmsk/conclave/internal/store"
)

// configureEffort sets the implementer route's effort in the configuration
// PrepareAttempt records from. The live router keeps its own copy.
func (f *fixture) configureEffort(effort string) {
	cfg := f.a.d.RouterConfig
	cfg.Roles = maps.Clone(cfg.Roles)
	route := cfg.Roles[contracts.RoleImplementer]
	route.Effort = effort
	cfg.Roles[contracts.RoleImplementer] = route
	f.a.d.RouterConfig = cfg
}

// routeAtEffort replaces the live router with one whose implementer route
// asks for effort, as a worker with a changed configuration would have.
func (f *fixture) routeAtEffort(effort string) {
	f.t.Helper()
	recorded := f.a.d.RouterConfig
	f.configureEffort(effort)
	access := map[string]llm.RepoAccess{testRepo: {Tier: contracts.TierPublic, Roles: []contracts.Role{contracts.RoleImplementer}}}
	router, err := llm.New(f.a.d.RouterConfig, map[string]llm.Provider{llm.ProviderAnthropic: f.model},
		llm.NewDirectoryRepos(store.NewRepoDirectory(appPool), access), store.NewCostLedger(appPool))
	f.must(err)
	f.a.d.Router, f.a.d.RouterConfig = router, recorded
}

// effortRows counts the attempt's rows holding effort; empty means NULL.
func (f *fixture) effortRows(attemptID, effort string) int {
	return f.count(`SELECT count(*) FROM attempts WHERE id = $1 AND effort IS NOT DISTINCT FROM NULLIF($2, '')`, attemptID, effort)
}

// TestPrepareAttemptRecordsEffort: the implementer route's effort reaches
// the attempt row, and a route without one leaves it NULL.
func TestPrepareAttemptRecordsEffort(t *testing.T) {
	for _, effort := range []string{"medium", ""} {
		t.Run("effort="+effort, func(t *testing.T) {
			f := newFixture(t)
			f.configureEffort(effort)
			_, ref, _ := f.attempt()
			equalInt(t, "rows with the configured effort", f.effortRows(ref.AttemptID, effort), 1)
		})
	}
}

// TestRunAttemptRecordsEffortThatRan: an attempt prepared under one effort
// and run under another records what ran, none included.
func TestRunAttemptRecordsEffortThatRan(t *testing.T) {
	for _, ran := range []string{"medium", ""} {
		t.Run("ran="+ran, func(t *testing.T) {
			f := newFixture(t, ReadFileTurn("NOTES.md"))
			f.sandboxes.files["NOTES.md"] = "notes"
			f.configureEffort("high")
			task, ref, ap := f.attempt()
			equalInt(t, "prepared at high", f.effortRows(ref.AttemptID, "high"), 1)
			f.routeAtEffort(ran)
			_, err := f.runAttempt(f.runInput(task, ref, ap))
			f.must(err)
			if got := f.model.Requests()[0].Effort; got != ran {
				t.Fatalf("the run asked for effort %q, want %q", got, ran)
			}
			equalInt(t, "rows with the effort that ran", f.effortRows(ref.AttemptID, ran), 1)
		})
	}
}
