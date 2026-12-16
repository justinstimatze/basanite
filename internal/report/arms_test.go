package report

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/justinstimatze/basanite/internal/corpus"
)

func TestArmForStableAndBalanced(t *testing.T) {
	held := 0
	for i := 0; i < 4000; i++ {
		s := fmt.Sprintf("session-%d", i)
		a := ArmFor(s, 0.5)
		if a != ArmFor(s, 0.5) {
			t.Fatalf("ArmFor(%q) changed between calls", s)
		}
		if a == ArmHeld {
			held++
		}
	}
	if held < 1800 || held > 2200 {
		t.Fatalf("held %d of 4000 at holdback 0.5", held)
	}
	if ArmFor("x", 0) != ArmShown || ArmFor("x", 1) != ArmHeld {
		t.Fatal("holdback 0 must show every session and 1 hold every one")
	}
}

// Turns before a session's first claim do not count, a word lemma matches
// the token stream, and a phrase lemma matches the text.
func TestTallyTurns(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	tallies := GroupArms([]ArmRecord{
		{Session: "a", Arm: ArmShown, At: t0, Lemmas: []string{"spine"}},
		{Session: "a", Arm: ArmShown, At: t0.Add(time.Hour), Lemmas: []string{"that said"}},
	})
	TallyTurns(tallies, []corpus.Turn{
		{Session: "a", Time: t0.Add(-time.Minute), Text: "spine spine spine"},
		{Session: "a", Time: t0.Add(time.Minute), Text: "The spine holds. That said, the spines bend."},
		{Session: "b", Time: t0.Add(time.Minute), Text: "spine"},
	})
	a := tallies["a"]
	if a.Hits["spine"] != 2 || a.Hits["that said"] != 1 {
		t.Fatalf("hits = %v, want spine 2, that said 1", a.Hits)
	}
	if a.Words == 0 {
		t.Fatal("words not counted")
	}
}

func syntheticArms(nShown, nHeld int, shownHits, heldHits int) map[string]*SessionTally {
	out := map[string]*SessionTally{}
	add := func(arm string, n, hits int) {
		for i := 0; i < n; i++ {
			id := fmt.Sprintf("%s-%d", arm, i)
			out[id] = &SessionTally{Session: id, Arm: arm, Lemmas: map[string]bool{"spine": true},
				Words: 1000, Hits: map[string]int{"spine": hits + i%3}}
		}
	}
	add(ArmShown, nShown, shownHits)
	add(ArmHeld, nHeld, heldHits)
	return out
}

func TestRenderAB(t *testing.T) {
	if out := RenderAB(syntheticArms(5, 5, 1, 4)); !strings.Contains(out, "Not enough yet") {
		t.Fatalf("small sample printed a ratio:\n%s", out)
	}
	if out := RenderAB(syntheticArms(30, 30, 1, 6)); !strings.Contains(out, "less: the injection is doing something") {
		t.Fatalf("clear drop not reported:\n%s", out)
	}
	if out := RenderAB(syntheticArms(30, 30, 6, 1)); !strings.Contains(out, "MORE") {
		t.Fatalf("clear rise not reported:\n%s", out)
	}
	if out := RenderAB(syntheticArms(30, 30, 3, 3)); !strings.Contains(out, "No difference") {
		t.Fatalf("equal arms not reported as no difference:\n%s", out)
	}
}
