// Package follow keeps the known-tics list in step with Wikipedia's "Signs of
// AI writing" page, the field guide WikiProject AI Cleanup maintains.
//
// The page's "Words to watch" boxes change most weeks. Most of what they list
// is encyclopedia register (nestled, boasts, renowned) that a coding
// assistant's transcripts never contain: on the first run against 30 days of
// one user's transcripts, 74 of 95 plain terms never occurred and none cleared
// the floor below. So the page is treated as a candidate pool, the way the
// earlier "Claude Bingo" seed should have been. A term joins the user's list
// only when it has stayed on the page for a week and the user's own
// transcripts use it at the rate a curated word needs before it is ever shown.
//
// The list stays the user's. A term this command added and the user later
// deleted is remembered and never offered again, and nothing is removed from
// the list when the page drops a term: the user's transcripts, not the page,
// decide whether a lean still matters, and `basanite audit` reports that.
//
// The page's text is CC BY-SA; the terms are fetched at run time and each
// addition is attributed to the revision it came from, rather than shipped in
// this repository.
package follow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Page is the wiki page followed.
const Page = "Wikipedia:Signs_of_AI_writing"

// DefaultAPI is the MediaWiki action API the page is read through.
const DefaultAPI = "https://en.wikipedia.org/w/api.php"

// userAgent follows Wikimedia's policy: a tool name and a way to reach its
// maintainers, no personal contact.
const userAgent = "basanite-follow (+https://github.com/justinstimatze/basanite)"

// Revision is one fetched copy of the page.
type Revision struct {
	ID       int64
	Wikitext string
}

// Fetch reads the page's current wikitext through the action API.
func Fetch(ctx context.Context, client *http.Client, api string) (Revision, error) {
	q := url.Values{
		"action":        {"parse"},
		"page":          {Page},
		"prop":          {"wikitext|revid"},
		"format":        {"json"},
		"formatversion": {"2"},
		"redirects":     {"1"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, api+"?"+q.Encode(), nil)
	if err != nil {
		return Revision{}, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := client.Do(req)
	if err != nil {
		return Revision{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Revision{}, fmt.Errorf("fetch %s: HTTP %d", Page, resp.StatusCode)
	}
	var body struct {
		Error *struct {
			Code string `json:"code"`
			Info string `json:"info"`
		} `json:"error"`
		Parse struct {
			RevID    int64  `json:"revid"`
			Wikitext string `json:"wikitext"`
		} `json:"parse"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&body); err != nil {
		return Revision{}, fmt.Errorf("fetch %s: %w", Page, err)
	}
	if body.Error != nil {
		return Revision{}, fmt.Errorf("fetch %s: %s: %s", Page, body.Error.Code, body.Error.Info)
	}
	if body.Parse.RevID == 0 || body.Parse.Wikitext == "" {
		return Revision{}, fmt.Errorf("fetch %s: empty response", Page)
	}
	return Revision{ID: body.Parse.RevID, Wikitext: body.Parse.Wikitext}, nil
}

var (
	boxRE    = regexp.MustCompile(`\{\{tmbox\|image=none\|text=Words to watch:(.*)`)
	refRE    = regexp.MustCompile(`<ref[^>]*/>|<ref[^>]*>.*?</ref>`)
	italicRE = regexp.MustCompile(`''(.+?)''(\s*\()?`)
	tagRE    = regexp.MustCompile(`<[^>]*>`)
)

// Terms extracts the plain terms from every "Words to watch" box. Entries
// with slots ("[claim] should be…"), ellipses or more than one alternation
// are templates rather than words and are left out: the phrase matcher
// matches surface words verbatim and cannot fill a slot. A single-word
// alternation ("intricate/intricacies") becomes both words.
//
// A phrase the page qualifies in parentheses ("such as" (before exhaustive
// word lists)) is left out too: the qualifier is the whole sign, and a
// verbatim match would count every ordinary use. A qualified single word
// ("tapestry" (as an abstract noun)) stays, because the report's judge reads
// a word's sense before it is ever shown.
func Terms(wikitext string) []string {
	seen := map[string]bool{}
	for _, m := range boxRE.FindAllStringSubmatch(wikitext, -1) {
		box := refRE.ReplaceAllString(m[1], "")
		for _, it := range italicRE.FindAllStringSubmatch(box, -1) {
			qualified := it[2] != ""
			t := strings.ToLower(tagRE.ReplaceAllString(it[1], ""))
			t = strings.ReplaceAll(t, "&nbsp;", " ")
			t = strings.Trim(t, " .…!,&;")
			t = strings.Join(strings.Fields(t), " ")
			switch {
			case t == "", strings.ContainsAny(t, "[]"), strings.Contains(t, "..."), strings.Contains(t, "…"):
				continue
			case strings.Count(t, "/") == 1 && !strings.Contains(t, " "):
				for _, w := range strings.Split(t, "/") {
					if w != "" {
						seen[w] = true
					}
				}
			case strings.Contains(t, "/"), qualified && strings.Contains(t, " "):
				continue
			default:
				seen[t] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for t := range seen {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// State is what follow remembers between runs.
type State struct {
	LastRevision int64                `json:"last_revision"`
	LastFetched  time.Time            `json:"last_fetched"`
	FirstSeen    map[string]time.Time `json:"first_seen"`        // term -> first fetch that carried it
	Added        map[string]int64     `json:"added"`             // term -> revision it was added from
	Dropped      map[string]time.Time `json:"dropped,omitempty"` // added by follow, later deleted by the user
}

// LoadState reads the state file; a missing file is an empty state.
func LoadState(path string) (*State, error) {
	st := &State{}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(b, st); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	if st.FirstSeen == nil {
		st.FirstSeen = map[string]time.Time{}
	}
	if st.Added == nil {
		st.Added = map[string]int64{}
	}
	if st.Dropped == nil {
		st.Dropped = map[string]time.Time{}
	}
	return st, nil
}

// Save writes the state atomically.
func (s *State) Save(path string) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Observe records a fetch: terms new to the page get a first-seen time, and
// terms that left the page lose theirs, so a term that is removed and
// restored has to wait out the full week again.
func (s *State) Observe(rev Revision, terms []string, now time.Time) {
	on := map[string]bool{}
	for _, t := range terms {
		on[t] = true
		if _, ok := s.FirstSeen[t]; !ok {
			s.FirstSeen[t] = now
		}
	}
	for t := range s.FirstSeen {
		if !on[t] {
			delete(s.FirstSeen, t)
		}
	}
	s.LastRevision, s.LastFetched = rev.ID, now
}

// NoteDeletions marks every term follow added that is no longer in the
// user's list as dropped, so it is never offered again.
func (s *State) NoteDeletions(inList func(string) bool, now time.Time) []string {
	var gone []string
	for t := range s.Added {
		if !inList(t) {
			gone = append(gone, t)
			s.Dropped[t] = now
			delete(s.Added, t)
		}
	}
	sort.Strings(gone)
	return gone
}

// Candidates are the terms that have been on the page for at least minAge,
// are not already in the list, and were never dropped by the user.
func (s *State) Candidates(inList func(string) bool, now time.Time, minAge time.Duration) (ready, waiting []string) {
	for t, first := range s.FirstSeen {
		if inList(t) {
			continue
		}
		if _, ok := s.Dropped[t]; ok {
			continue
		}
		if now.Sub(first) >= minAge {
			ready = append(ready, t)
		} else {
			waiting = append(waiting, t)
		}
	}
	sort.Strings(ready)
	sort.Strings(waiting)
	return ready, waiting
}

// Usage is a term's count in the user's transcripts.
type Usage struct {
	Term     string
	Hits     int
	Rate     float64 // per 1k tokens
	Projects int
}

// Floors mirror what a curated entry must clear before the report shows it,
// so follow adds nothing that could only ever sit in the list unseen.
type Floors struct {
	WordRate     float64 // per 1k tokens (report's MinChronicRate)
	WordProjects int     // report's chronic dispersion floor
	PhraseHits   int     // report's MinPhraseCount
}

// Admit reports whether a term clears the floors. A phrase also needs the
// word's project spread: the report trusts a curated phrase without one
// because the user chose it, and a page edit is not that choice.
func (f Floors) Admit(u Usage) bool {
	if strings.Contains(u.Term, " ") {
		return u.Hits >= f.PhraseHits && u.Projects >= f.WordProjects
	}
	return u.Rate >= f.WordRate && u.Projects >= f.WordProjects
}

// Append adds terms to the list file under one attributed comment block.
func Append(listPath string, terms []string, rev int64, now time.Time) error {
	if len(terms) == 0 {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(listPath), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(listPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n# --- added by `basanite follow` %s: on Wikipedia's \"Signs of AI writing\"\n", now.Format("2006-01-02"))
	fmt.Fprintf(&b, "#     (revision %d, CC BY-SA 4.0) and in use in your own transcripts.\n", rev)
	fmt.Fprintf(&b, "#     Delete any line freely; follow will not add it back.\n")
	for _, t := range terms {
		b.WriteString(t + "\n")
	}
	if _, err := f.WriteString(b.String()); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
