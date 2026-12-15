package follow

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// A trimmed copy of the page's box markup, refs included, in the shapes the
// live page uses.
const page = `== Language ==
{{tmbox|image=none|text=Words to watch: {{strong|''Additionally'' (especially beginning a sentence),<ref name="geng" /> ''delve'',<ref name="Kriss">{{Cite web|title=x}}</ref> ''intricate/intricacies'', ''tapestry'' (as an abstract noun)}} }}
Body text with ''italic prose'' that is not in a box.
{{tmbox|image=none|text=Words to watch: {{strong|''I hope this helps'', ''such as'' (before exhaustive word lists), ''[claim] should be [treated/presented] as... rather than...'', ''in connection with/to ...'', ''let me know''&nbsp;''...'', ''boasts/features/maintains/offers [a]''}} }}
`

func TestTerms(t *testing.T) {
	got := Terms(page)
	want := []string{"additionally", "delve", "i hope this helps", "intricacies", "intricate", "let me know", "tapestry"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Terms:\n got %q\nwant %q", got, want)
	}
}

func TestFetch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") != Page || !strings.Contains(r.UserAgent(), "basanite") {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		w.Write([]byte(`{"parse":{"title":"x","revid":42,"wikitext":"{{tmbox|image=none|text=Words to watch: ''delve''}}"}}`))
	}))
	defer srv.Close()
	rev, err := Fetch(context.Background(), srv.Client(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if rev.ID != 42 || !reflect.DeepEqual(Terms(rev.Wikitext), []string{"delve"}) {
		t.Fatalf("got %+v", rev)
	}
}

func TestFetchAPIError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"error":{"code":"missingtitle","info":"The page you specified doesn't exist."}}`))
	}))
	defer srv.Close()
	if _, err := Fetch(context.Background(), srv.Client(), srv.URL); err == nil || !strings.Contains(err.Error(), "missingtitle") {
		t.Fatalf("want missingtitle error, got %v", err)
	}
}

func TestWeekOnPageAndDeletionMemory(t *testing.T) {
	day := 24 * time.Hour
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	st, err := LoadState(filepath.Join(t.TempDir(), "absent.json"))
	if err != nil {
		t.Fatal(err)
	}
	list := map[string]bool{"delve": true}
	in := func(s string) bool { return list[s] }

	st.Observe(Revision{ID: 1}, []string{"delve", "tapestry", "robust"}, t0)
	if ready, waiting := st.Candidates(in, t0.Add(3*day), 7*day); len(ready) != 0 || len(waiting) != 2 {
		t.Fatalf("day 3: ready %v waiting %v", ready, waiting)
	}

	// robust leaves the page and comes back: its week starts again.
	st.Observe(Revision{ID: 2}, []string{"delve", "tapestry"}, t0.Add(4*day))
	st.Observe(Revision{ID: 3}, []string{"delve", "tapestry", "robust"}, t0.Add(5*day))
	ready, waiting := st.Candidates(in, t0.Add(8*day), 7*day)
	if !reflect.DeepEqual(ready, []string{"tapestry"}) || !reflect.DeepEqual(waiting, []string{"robust"}) {
		t.Fatalf("day 8: ready %v waiting %v", ready, waiting)
	}

	// follow adds tapestry; the user deletes it; it is never offered again.
	st.Added["tapestry"] = 3
	if gone := st.NoteDeletions(in, t0.Add(9*day)); !reflect.DeepEqual(gone, []string{"tapestry"}) {
		t.Fatalf("deletions %v", gone)
	}
	if ready, _ := st.Candidates(in, t0.Add(30*day), 7*day); !reflect.DeepEqual(ready, []string{"robust"}) {
		t.Fatalf("day 30: ready %v", ready)
	}
}

func TestStateRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "follow.json")
	st, _ := LoadState(path)
	now := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	st.Observe(Revision{ID: 7}, []string{"delve"}, now)
	st.Added["robust"] = 7
	if err := st.Save(path); err != nil {
		t.Fatal(err)
	}
	back, err := LoadState(path)
	if err != nil {
		t.Fatal(err)
	}
	if back.LastRevision != 7 || !back.FirstSeen["delve"].Equal(now) || back.Added["robust"] != 7 {
		t.Fatalf("round trip: %+v", back)
	}
}

func TestAdmit(t *testing.T) {
	f := Floors{WordRate: 0.2, WordProjects: 3, PhraseHits: 5}
	cases := []struct {
		u    Usage
		want bool
	}{
		{Usage{Term: "delve", Rate: 0.25, Projects: 3}, true},
		{Usage{Term: "delve", Rate: 0.25, Projects: 2}, false},
		{Usage{Term: "delve", Rate: 0.1, Projects: 9}, false},
		{Usage{Term: "let me know", Hits: 5, Projects: 3}, true},
		{Usage{Term: "of course", Hits: 6, Projects: 2}, false},
		{Usage{Term: "let me know", Hits: 4, Rate: 9, Projects: 9}, false},
	}
	for _, c := range cases {
		if got := f.Admit(c.u); got != c.want {
			t.Errorf("Admit(%+v) = %v, want %v", c.u, got, c.want)
		}
	}
}

func TestAppend(t *testing.T) {
	path := filepath.Join(t.TempDir(), "known-tics.txt")
	os.WriteFile(path, []byte("load-bearing\n"), 0o644)
	if err := Append(path, []string{"delve", "let me know"}, 99, time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	s := string(b)
	for _, want := range []string{"load-bearing\n", "revision 99", "\ndelve\n", "\nlet me know\n"} {
		if !strings.Contains(s, want) {
			t.Errorf("list missing %q:\n%s", want, s)
		}
	}
	if err := Append(path, nil, 100, time.Now()); err != nil {
		t.Fatal(err)
	}
	if b2, _ := os.ReadFile(path); string(b2) != s {
		t.Error("an empty append changed the file")
	}
}
