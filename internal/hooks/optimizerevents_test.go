package hooks

import "testing"

// Every hook optimizer names the handlers it acts through, each one a real `trove hook` event, and no name is listed
// that the hooks do not implement.
func TestEveryHookOptimizerNamesTheHandlersItActsThrough(t *testing.T) {
	known := map[string]bool{}
	for _, e := range Events {
		known[e] = true
	}
	impl := map[string]bool{}
	for _, n := range OptimizerNames {
		impl[n] = true
		hs := HandlersOf(n)
		if len(hs) == 0 {
			t.Errorf("%s: no handler listed", n)
		}
		for _, h := range hs {
			if !known[h] {
				t.Errorf("%s: handler %q is not a `trove hook` event", n, h)
			}
		}
	}
	for n := range optimizerHandlers {
		if !impl[n] {
			t.Errorf("%q has handlers but is not in OptimizerNames", n)
		}
	}
}
