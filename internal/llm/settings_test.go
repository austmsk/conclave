package llm_test

import (
	"encoding/json"
	"testing"

	"github.com/austmsk/conclave/internal/contracts"
	"github.com/austmsk/conclave/internal/llm"
	"github.com/austmsk/conclave/internal/llm/faketest"
)

// settingsHarness routes the implementer to one model with a fallback.
func settingsHarness(t *testing.T, effort string, primary, fallback *faketest.Provider) harness {
	t.Helper()
	cfg := llm.Config{
		Budgets: testBudgets,
		Models:  map[string]llm.ModelConfig{"first": model(llm.ProviderAnthropic), "second": model(llm.ProviderOpenAI)},
		Roles: map[contracts.Role]llm.RoleRoute{
			contracts.RoleImplementer: {Model: "first", Fallbacks: []string{"second"}, Effort: effort},
		},
	}
	f := fakes()
	f[llm.ProviderAnthropic], f[llm.ProviderOpenAI] = primary, fallback
	repos := llm.StaticRepos{repoID: policy(contracts.TierPublic, contracts.RoleImplementer)}
	return newHarness(t, cfg, f, repos, 1<<30)
}

// TestEffortReachesProvenance: the route's effort is asked of every model
// in the chain and recorded in the reply's provenance; absent stays empty.
func TestEffortReachesProvenance(t *testing.T) {
	for _, effort := range []string{"", "low", "medium", "high", "xhigh", "max"} {
		t.Run("effort="+effort, func(t *testing.T) {
			primary := faketest.New(faketest.Turn{Error: "unavailable"})
			fallback := faketest.New(endTurn(10, 5))
			resp, err := complete(settingsHarness(t, effort, primary, fallback), contracts.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			if resp.Provenance.Effort != effort {
				t.Errorf("provenance effort %q, want %q", resp.Provenance.Effort, effort)
			}
			for _, p := range []*faketest.Provider{primary, fallback} {
				if got := p.Requests()[0].Effort; got != effort {
					t.Errorf("request effort %q, want %q", got, effort)
				}
			}
		})
	}
}

// TestRefusalTriesNoFallback: a refusal is an answer, so no other model is
// asked; it is charged and passed on with its category.
func TestRefusalTriesNoFallback(t *testing.T) {
	primary := faketest.New(faketest.Turn{Response: faketest.Response{
		StopReason: contracts.StopRefusal, RefusalCategory: "cyber",
		ProviderContent: json.RawMessage(`{}`), InputTokens: 10, OutputTokens: 5,
	}})
	fallback := faketest.New(endTurn(10, 5))
	h := settingsHarness(t, "", primary, fallback)
	resp, err := complete(h, contracts.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StopReason != contracts.StopRefusal || resp.RefusalCategory != "cyber" || string(resp.ProviderContent) != "{}" {
		t.Errorf("reply %+v", resp)
	}
	if len(fallback.Requests()) != 0 {
		t.Error("the fallback was asked after a refusal")
	}
	if got := h.scoped.TokensUsed(); got != 15 {
		t.Errorf("%d tokens charged, want 15", got)
	}
}
