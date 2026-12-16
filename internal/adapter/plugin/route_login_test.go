package plugin

import (
	"testing"

	"github.com/usetrove/trove/internal/config"
	"github.com/usetrove/trove/internal/optimize"
)

func TestModelRouterOnlyActsForAPIKeyLogins(t *testing.T) {
	s := &Server{}
	src := map[string]string{optimize.OptimizerModelRouter: config.StateOn, "noise_normalizer": config.StateOn}
	for login, want := range map[string]string{LoginAPIKey: config.StateOn, LoginCopilot: config.StateShadow, LoginUnknown: config.StateShadow} {
		got := s.statesFor(&sessionState{}, Session{Harness: "opencode", Login: login, States: src})
		if got[optimize.OptimizerModelRouter] != want {
			t.Errorf("%s: model_router %q, want %q", login, got[optimize.OptimizerModelRouter], want)
		}
	}
	if got := s.statesFor(&sessionState{}, Session{Harness: "opencode", Login: LoginCopilot, States: src}); got["noise_normalizer"] != config.StateOn {
		t.Error("other optimizers keep their state for Copilot")
	}
}

func TestEffortToolTurnsOnlyActsForAPIKeyLogins(t *testing.T) {
	s := &Server{}
	src := map[string]string{optimize.OptimizerEffortToolTurns: config.StateOn, "noise_normalizer": config.StateOn}
	for login, want := range map[string]string{LoginAPIKey: config.StateOn, LoginCopilot: config.StateShadow, LoginUnknown: config.StateShadow} {
		got := s.statesFor(&sessionState{}, Session{Harness: "opencode", Login: login, States: src})
		if got[optimize.OptimizerEffortToolTurns] != want {
			t.Errorf("%s: effort_tool_turns %q, want %q", login, got[optimize.OptimizerEffortToolTurns], want)
		}
	}
}

// result_compactor rewrites requests only for an API key: a subscription or Copilot login gets it in shadow (rule 3).
func TestResultCompactorOnlyActsForAPIKeyLogins(t *testing.T) {
	s := &Server{}
	src := map[string]string{config.OptimizerResultCompactor: config.StateOn}
	for login, want := range map[string]string{LoginAPIKey: config.StateOn, LoginCopilot: config.StateShadow, LoginUnknown: config.StateShadow, "oauth": config.StateShadow} {
		got := s.statesFor(&sessionState{}, Session{Harness: "opencode", Login: login, States: src})
		if got[config.OptimizerResultCompactor] != want {
			t.Errorf("%s: result_compactor %q, want %q", login, got[config.OptimizerResultCompactor], want)
		}
	}
}

// json_tables rewrites requests only for an API key, like result_compactor (rule 3).
func TestJSONTablesOnlyActsForAPIKeyLogins(t *testing.T) {
	s := &Server{}
	src := map[string]string{config.OptimizerJSONTables: config.StateOn}
	for login, want := range map[string]string{LoginAPIKey: config.StateOn, LoginCopilot: config.StateShadow, LoginUnknown: config.StateShadow} {
		got := s.statesFor(&sessionState{}, Session{Harness: "opencode", Login: login, States: src})
		if got[config.OptimizerJSONTables] != want {
			t.Errorf("%s: json_tables %q, want %q", login, got[config.OptimizerJSONTables], want)
		}
	}
}
