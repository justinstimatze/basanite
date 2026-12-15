package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/justinstimatze/basanite/internal/audit"
	"github.com/justinstimatze/basanite/internal/corpus"
	"github.com/justinstimatze/basanite/internal/follow"
	"github.com/justinstimatze/basanite/internal/knowntics"
	"github.com/justinstimatze/basanite/internal/report"
	"github.com/justinstimatze/basanite/internal/text"
)

// runFollow fetches Wikipedia's "Signs of AI writing" page and adds to the
// known-tics list the terms that have stayed on it for a week and that the
// user's own transcripts already use often enough to be shown. Meant to run
// weekly from a timer; see the README.
func runFollow(args []string) error {
	def := defaultReportOptions()
	fs := flag.NewFlagSet("follow", flag.ExitOnError)
	var (
		dir    = fs.String("dir", defaultDir(), "transcript root to count in")
		days   = fs.Int("days", 30, "how far back to count")
		list   = fs.String("list", knownTicsPath(), "known-tics list to add to")
		api    = fs.String("api", follow.DefaultAPI, "MediaWiki action API")
		minAge = fs.Duration("min-age", 7*24*time.Hour, "how long a term must stay on the page before it is considered")
		dryRun = fs.Bool("dry-run", false, "report what would be added; write nothing")
	)
	fs.Parse(args)
	floors := follow.Floors{WordRate: def.MinChronicRate, WordProjects: 3, PhraseHits: def.MinPhraseCount}

	stateDir, err := report.StateDir()
	if err != nil {
		return err
	}
	statePath := filepath.Join(stateDir, "follow.json")
	st, err := follow.LoadState(statePath)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	rev, err := follow.Fetch(ctx, &http.Client{}, *api)
	if err != nil {
		return err
	}
	terms := follow.Terms(rev.Wikitext)
	if len(terms) == 0 {
		// The page's markup changed under the parser. Saying so beats
		// recording an empty page, which would reset every term's week.
		return fmt.Errorf("revision %d: no \"Words to watch\" terms found; the page layout may have changed", rev.ID)
	}

	now := time.Now().UTC()
	known, _ := knowntics.Load(*list)
	inList := func(t string) bool {
		if strings.Contains(t, " ") {
			for _, p := range known.Phrases {
				if p == t {
					return true
				}
			}
			return false
		}
		return known.Words[text.Lemma(t)]
	}

	st.Observe(rev, terms, now)
	gone := st.NoteDeletions(inList, now)
	ready, waiting := st.Candidates(inList, now, *minAge)

	fmt.Printf("%s revision %d: %d terms, %d ready, %d still inside their first %s\n",
		follow.Page, rev.ID, len(terms), len(ready), len(waiting), *minAge)
	for _, t := range gone {
		fmt.Printf("  you deleted %q; it will not be added again\n", t)
	}

	var add []string
	if len(ready) > 0 {
		turns, err := corpus.Read(*dir, now.AddDate(0, 0, -*days))
		if err != nil {
			return err
		}
		res := audit.Run(candidateSet(ready), nil, turns, *days, nil)
		for _, e := range res.Entries {
			u := follow.Usage{Term: e.Term, Hits: e.Hits, Rate: e.Rate, Projects: e.Projects}
			if floors.Admit(u) {
				add = append(add, e.Term)
				fmt.Printf("  add %-28q %d hits, %.3f/1k, %d projects\n", e.Term, e.Hits, e.Rate, e.Projects)
			}
		}
		fmt.Printf("counted %d candidates over %d turns (%dd): %d clear the floor (words %.1f/1k in %d+ projects, phrases %d+ uses in %d+ projects)\n",
			len(ready), res.Turns, *days, len(add), floors.WordRate, floors.WordProjects, floors.PhraseHits, floors.WordProjects)
	}

	if *dryRun {
		fmt.Println("dry run: nothing written")
		return nil
	}
	if err := follow.Append(*list, add, rev.ID, now); err != nil {
		return err
	}
	for _, t := range add {
		st.Added[t] = rev.ID
	}
	return st.Save(statePath)
}

// candidateSet shapes candidate terms the way knowntics.Load would, so the
// audit counts them exactly as the list will once they are in it.
func candidateSet(terms []string) *knowntics.Set {
	s := &knowntics.Set{Words: map[string]bool{}}
	for _, t := range terms {
		if strings.Contains(t, " ") {
			s.Phrases = append(s.Phrases, t)
		} else {
			s.Words[text.Lemma(t)] = true
		}
	}
	return s
}
