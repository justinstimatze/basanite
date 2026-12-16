package report

import (
	"bufio"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/justinstimatze/basanite/internal/corpus"
	"github.com/justinstimatze/basanite/internal/text"
)

// ArmsName is the hold-back log, kept beside report.json in the state dir.
const ArmsName = "arms.jsonl"

// Arm names. A held session claims its injection like a shown one and logs
// the same selection, then prints nothing, so the two halves differ only in
// whether the block reached the prompt.
const (
	ArmShown = "shown"
	ArmHeld  = "held"
)

// ArmRecord is one claimed injection: which session, which arm, when, and
// the lemmas the block carried (or would have carried, when held).
type ArmRecord struct {
	Session string    `json:"session"`
	Arm     string    `json:"arm"`
	At      time.Time `json:"at"`
	Lemmas  []string  `json:"lemmas"`
}

// ArmFor assigns a session to an arm from a hash of its id, so every prompt
// in a session lands in the same arm without any stored state. holdback is
// the share of sessions held back: 0 shows every session, 1 holds every one.
func ArmFor(session string, holdback float64) string {
	if holdback <= 0 {
		return ArmShown
	}
	h := fnv.New32a()
	h.Write([]byte(session))
	if float64(h.Sum32()%10000) < holdback*10000 {
		return ArmHeld
	}
	return ArmShown
}

// AppendArm adds one record to the log. Best-effort, like the ledger: the
// caller ignores the error rather than fail a prompt over it.
func AppendArm(path string, rec ArmRecord) error {
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(b, '\n'))
	return err
}

// LoadArms reads the log; a missing file is an empty log. Malformed lines
// are skipped.
func LoadArms(path string) ([]ArmRecord, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []ArmRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		var r ArmRecord
		if json.Unmarshal(sc.Bytes(), &r) == nil && r.Session != "" {
			out = append(out, r)
		}
	}
	return out, sc.Err()
}

// SessionTally is one session's outcome: from its first claimed injection
// on, how many words it wrote and how many of them were the lemmas its
// blocks carried.
type SessionTally struct {
	Session string
	Arm     string
	Start   time.Time
	Lemmas  map[string]bool
	Words   int
	Hits    map[string]int
}

// GroupArms folds the log into one tally per session: the session's arm, its
// first claim time, and the union of the lemmas its blocks carried.
func GroupArms(recs []ArmRecord) map[string]*SessionTally {
	out := map[string]*SessionTally{}
	for _, r := range recs {
		t := out[r.Session]
		if t == nil {
			t = &SessionTally{Session: r.Session, Arm: r.Arm, Start: r.At, Lemmas: map[string]bool{}, Hits: map[string]int{}}
			out[r.Session] = t
		}
		if r.At.Before(t.Start) {
			t.Start = r.At
		}
		for _, l := range r.Lemmas {
			t.Lemmas[l] = true
		}
	}
	return out
}

// minArmSessions is how many sessions with output each arm needs before the
// comparison prints a ratio at all.
const minArmSessions = 20

// RenderAB compares the two arms: the rate of each session's own flagged
// lemmas per 1k words after its first claim, pooled per arm, with a
// percentile-bootstrap interval over sessions for the shown/held ratio.
func RenderAB(tallies map[string]*SessionTally) string {
	var b strings.Builder
	fmt.Fprintf(&b, "basanite ledger -ab — injection shown vs held back (sessions split by id hash).\n")
	fmt.Fprintf(&b, "Rate = the session's own flagged words per 1k words it wrote after its first claim.\n\n")
	arms := map[string][]*SessionTally{}
	for _, t := range tallies {
		if t.Words > 0 {
			arms[t.Arm] = append(arms[t.Arm], t)
		}
	}
	shown, held := arms[ArmShown], arms[ArmHeld]
	for _, arm := range []string{ArmShown, ArmHeld} {
		hits, words := pool(arms[arm])
		fmt.Fprintf(&b, "  %-6s %4d sessions  %8d words  %6d hits  %.2f/1k\n", arm, len(arms[arm]), words, hits, rate(hits, words))
	}
	if len(shown) < minArmSessions || len(held) < minArmSessions {
		fmt.Fprintf(&b, "\nNot enough yet: each arm needs %d sessions with output.\n", minArmSessions)
		return b.String()
	}
	ratio := armRatio(shown, held)
	lo, hi := bootstrapRatio(shown, held, 2000)
	fmt.Fprintf(&b, "\n  shown/held = %.2f  (95%% bootstrap %.2f–%.2f)\n", ratio, lo, hi)
	switch {
	case hi < 1:
		b.WriteString("  Injected sessions use their flagged words less: the injection is doing something.\n")
	case lo > 1:
		b.WriteString("  Injected sessions use their flagged words MORE: naming the word may be priming it.\n")
	default:
		b.WriteString("  No difference the interval can tell from zero yet.\n")
	}
	writePerLemma(&b, shown, held)
	return b.String()
}

func pool(ts []*SessionTally) (hits, words int) {
	for _, t := range ts {
		words += t.Words
		for _, n := range t.Hits {
			hits += n
		}
	}
	return hits, words
}

func rate(hits, words int) float64 {
	if words == 0 {
		return 0
	}
	return float64(hits) / float64(words) * 1000
}

func armRatio(shown, held []*SessionTally) float64 {
	hs, ws := pool(shown)
	hh, wh := pool(held)
	if hh == 0 || ws == 0 {
		return math.NaN()
	}
	return rate(hs, ws) / rate(hh, wh)
}

// bootstrapRatio resamples sessions within each arm. Fixed seed so the same
// log prints the same interval.
func bootstrapRatio(shown, held []*SessionTally, n int) (lo, hi float64) {
	rng := rand.New(rand.NewPCG(1, 2))
	draw := func(ts []*SessionTally) []*SessionTally {
		out := make([]*SessionTally, len(ts))
		for i := range out {
			out[i] = ts[rng.IntN(len(ts))]
		}
		return out
	}
	rs := make([]float64, 0, n)
	for i := 0; i < n; i++ {
		if r := armRatio(draw(shown), draw(held)); !math.IsNaN(r) && !math.IsInf(r, 0) {
			rs = append(rs, r)
		}
	}
	if len(rs) == 0 {
		return math.NaN(), math.NaN()
	}
	sort.Float64s(rs)
	return rs[len(rs)*25/1000], rs[len(rs)*975/1000]
}

// writePerLemma lists the lemmas carried in both arms, by how many sessions
// carried them, with each arm's rate. Descriptive only: no interval per word.
func writePerLemma(b *strings.Builder, shown, held []*SessionTally) {
	type row struct {
		lemma  string
		n      int
		rs, rh float64
		nS, nH int
	}
	acc := func(ts []*SessionTally) map[string][2]int {
		m := map[string][2]int{}
		for _, t := range ts {
			for l := range t.Lemmas {
				v := m[l]
				v[0] += t.Hits[l]
				v[1] += t.Words
				m[l] = v
			}
		}
		return m
	}
	count := func(ts []*SessionTally, l string) int {
		n := 0
		for _, t := range ts {
			if t.Lemmas[l] {
				n++
			}
		}
		return n
	}
	as, ah := acc(shown), acc(held)
	var rows []row
	for l, v := range as {
		w, ok := ah[l]
		if !ok {
			continue
		}
		r := row{lemma: l, rs: rate(v[0], v[1]), rh: rate(w[0], w[1]), nS: count(shown, l), nH: count(held, l)}
		r.n = r.nS + r.nH
		rows = append(rows, r)
	}
	if len(rows) == 0 {
		return
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].n != rows[j].n {
			return rows[i].n > rows[j].n
		}
		return rows[i].lemma < rows[j].lemma
	})
	b.WriteString("\n  per word (sessions shown/held, rate shown → held):\n")
	for i, r := range rows {
		if i == 12 {
			break
		}
		fmt.Fprintf(b, "    %-16s %3d/%-3d  %.2f → %.2f/1k\n", r.lemma, r.nS, r.nH, r.rs, r.rh)
	}
}

// TallyTurns counts, for each tallied session, the tokens it wrote at or after
// its first claim and how many were its own flagged lemmas. A phrase lemma
// (one with a space) is counted as a substring of the cleaned, lowercased
// text; a word lemma against the token stream, the same basis as `trend`.
func TallyTurns(tallies map[string]*SessionTally, turns []corpus.Turn) {
	for _, tr := range turns {
		t := tallies[tr.Session]
		if t == nil || tr.Time.Before(t.Start) {
			continue
		}
		toks := text.Tokens(tr.Text)
		t.Words += len(toks)
		for _, tok := range toks {
			if t.Lemmas[tok] {
				t.Hits[tok]++
			}
		}
		var lower string
		for l := range t.Lemmas {
			if !strings.Contains(l, " ") {
				continue
			}
			if lower == "" {
				lower = strings.ToLower(text.Clean(tr.Text))
			}
			t.Hits[l] += strings.Count(lower, l)
		}
	}
}
