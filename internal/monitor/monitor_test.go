package monitor

import "testing"

func TestAdvance(t *testing.T) {
	cases := []struct {
		name       string
		state      State
		fails      int
		ok         bool
		wantState  State
		wantFails  int
		wantChange bool
	}{
		{"first success", StateUnknown, 0, true, StateUp, 0, true},
		{"steady up", StateUp, 0, true, StateUp, 0, false},
		{"first failure from unknown", StateUnknown, 0, false, StateUnknown, 1, false},
		{"second failure from unknown", StateUnknown, 1, false, StateDown, 2, true},
		{"one failure while up is a blip", StateUp, 0, false, StateUp, 1, false},
		{"second failure while up", StateUp, 1, false, StateDown, 2, true},
		{"still down", StateDown, 5, false, StateDown, 6, false},
		{"recovery on first success", StateDown, 6, true, StateUp, 0, true},
		{"success resets the blip counter", StateUp, 1, true, StateUp, 0, false},
		{"failure after blip-reset counts fresh", StateUp, 0, false, StateUp, 1, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state, fails, changed := Advance(tc.state, tc.fails, tc.ok)
			if state != tc.wantState || fails != tc.wantFails || changed != tc.wantChange {
				t.Fatalf("Advance(%s, %d, %v) = (%s, %d, %v), want (%s, %d, %v)",
					tc.state, tc.fails, tc.ok, state, fails, changed,
					tc.wantState, tc.wantFails, tc.wantChange)
			}
		})
	}
}

// TestAdvanceFlapping hammers the machine with alternating results the
// way a flapping target would, and pins the exact transition sequence:
// a target that never fails twice in a row must never go DOWN.
func TestAdvanceFlapping(t *testing.T) {
	state, fails := StateUnknown, 0
	var transitions []State
	record := func(ok bool) {
		var changed bool
		state, fails, changed = Advance(state, fails, ok)
		if changed {
			transitions = append(transitions, state)
		}
	}
	record(true) // UNKNOWN -> UP
	for i := 0; i < 50; i++ {
		record(false) // blip
		record(true)  // recover before the second failure
	}
	if state != StateUp {
		t.Fatalf("state = %s, want UP", state)
	}
	if len(transitions) != 1 || transitions[0] != StateUp {
		t.Fatalf("transitions = %v, want [UP]", transitions)
	}
	// Two in a row finally take it down; one success brings it back.
	record(false)
	record(false)
	record(true)
	if len(transitions) != 3 || transitions[1] != StateDown || transitions[2] != StateUp {
		t.Fatalf("transitions = %v, want [UP DOWN UP]", transitions)
	}
}
