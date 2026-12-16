package install

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The settings file belongs to the user and holds hooks from many tools. The
// one unacceptable outcome is losing any of it, so this fixture carries a
// foreign hook on an event basanite also writes to, plus unrelated top-level
// keys.
const fixture = `{
  "model": "opus",
  "permissions": {"allow": ["Bash(git *)"]},
  "hooks": {
    "SessionStart": [
      {"matcher": "", "hooks": [{"type": "command", "command": "/usr/bin/other inject"}]},
      {"matcher": "", "hooks": [{"type": "command", "command": "/old/path/basanite refresh", "async": true}]}
    ],
    "PreToolUse": [
      {"matcher": "Bash", "hooks": [{"type": "command", "command": "/usr/bin/guard"}]}
    ]
  }
}`

func loadFixture(t *testing.T) (*Settings, string) {
	t.Helper()
	return loadJSON(t, fixture)
}

func loadJSON(t *testing.T, body string) (*Settings, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return s, path
}

func TestApplyPreservesEverythingElse(t *testing.T) {
	s, _ := loadFixture(t)
	s.Apply("/new/bin/basanite")

	var got map[string]any
	b, _ := s.Bytes()
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got["model"] != "opus" {
		t.Errorf("an unrelated top-level key was lost: %v", got["model"])
	}
	if _, ok := got["permissions"]; !ok {
		t.Error("permissions were lost")
	}
	hooks := got["hooks"].(map[string]any)
	if _, ok := hooks["PreToolUse"]; !ok {
		t.Error("an event basanite does not use was dropped")
	}
	if !strings.Contains(string(b), "/usr/bin/other inject") {
		t.Error("a foreign hook sharing an event with ours was lost")
	}
}

// Re-running after installing to a new path must repoint the hook, not stack a
// second registration that keeps running the old binary too.
func TestApplyRetargetsInsteadOfDuplicating(t *testing.T) {
	s, _ := loadFixture(t)
	changes := s.Apply("/new/bin/basanite")

	byEvent := map[string]Change{}
	for _, c := range changes {
		byEvent[c.Hook.Event] = c
	}
	if c := byEvent["SessionStart"]; c.Action != "updated" || c.Was != "/old/path/basanite refresh" {
		t.Errorf("stale registration should be updated in place, got %+v", c)
	}
	if c := byEvent["MessageDisplay"]; c.Action != "added" {
		t.Errorf("a missing hook should be added, got %+v", c)
	}

	b, _ := s.Bytes()
	if strings.Contains(string(b), "/old/path/basanite") {
		t.Errorf("the old path survived:\n%s", b)
	}
	if n := strings.Count(string(b), "basanite refresh"); n != 1 {
		t.Errorf("want exactly 1 refresh registration, got %d:\n%s", n, b)
	}

	// Idempotent: a second identical run changes nothing.
	second := s.Apply("/new/bin/basanite")
	for _, c := range second {
		if c.Action != "unchanged" {
			t.Errorf("re-running a settled install reported %q for %s", c.Action, c.Hook.Event)
		}
	}
	// ...and must not write, or the backup becomes a copy of the already
	// modified file and the original is gone.
	if !Settled(second) {
		t.Error("a fully-unchanged run must report settled so the caller skips the write")
	}
	if Settled(changes) {
		t.Error("the first run changed things and must not report settled")
	}
	if Settled(nil) {
		t.Error("no changes at all is not a settled install")
	}
}

// A prior install left the command up to date but the matcher stale — the shape a widened
// Hooks.Matcher produces on an existing machine. Action must read "updated", or -dry-run tells
// the caller nothing is changing right when it's about to repair a matcher, and Settled would
// tell the real install path to skip the write entirely, leaving the repair unapplied.
func TestApplyReportsUpdatedForMatcherOnlyChange(t *testing.T) {
	const staleMatcherFixture = `{
	  "hooks": {
	    "PreToolUse": [
	      {"matcher": "Write|Edit", "hooks": [{"type": "command", "command": "/bin/basanite writecheck"}]}
	    ]
	  }
	}`
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(staleMatcherFixture), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}

	changes := s.Apply("/bin/basanite")
	var pre Change
	for _, c := range changes {
		if c.Hook.Event == "PreToolUse" {
			pre = c
		}
	}
	if pre.Action != "updated" {
		t.Errorf("matcher-only change reported %q, want %q", pre.Action, "updated")
	}
	if Settled(changes) {
		t.Error("a matcher repair must not report settled, or the caller skips the write")
	}
	var got struct {
		Hooks struct {
			PreToolUse []struct {
				Matcher string `json:"matcher"`
			} `json:"PreToolUse"`
		} `json:"hooks"`
	}
	b, _ := s.Bytes()
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	var wantMatcher string
	for _, h := range Hooks {
		if h.Event == "PreToolUse" && h.Sub == "writecheck" {
			wantMatcher = h.Matcher
		}
	}
	if len(got.Hooks.PreToolUse) != 1 || got.Hooks.PreToolUse[0].Matcher != wantMatcher {
		t.Errorf("matcher not repaired to %q:\n%s", wantMatcher, b)
	}

	// Second run against the now-current matcher: genuinely unchanged.
	second := s.Apply("/bin/basanite")
	for _, c := range second {
		if c.Action != "unchanged" {
			t.Errorf("re-running against a repaired matcher reported %q for %s", c.Action, c.Hook.Event)
		}
	}
	if !Settled(second) {
		t.Error("a repaired matcher, re-applied, must report settled")
	}
}

func TestRemoveLeavesForeignHooksAlone(t *testing.T) {
	s, _ := loadFixture(t)
	s.Apply("/new/bin/basanite")
	s.Remove()

	b, _ := s.Bytes()
	if strings.Contains(string(b), "basanite") {
		t.Errorf("a basanite registration survived uninstall:\n%s", b)
	}
	if !strings.Contains(string(b), "/usr/bin/other inject") {
		t.Errorf("uninstall took a foreign hook with it:\n%s", b)
	}
	if !strings.Contains(string(b), "/usr/bin/guard") {
		t.Errorf("uninstall dropped an unrelated event:\n%s", b)
	}
	var got map[string]any
	json.Unmarshal(b, &got)
	if _, ok := got["hooks"].(map[string]any)["MessageDisplay"]; ok {
		t.Error("an event left with no hooks should be dropped, not left empty")
	}
}

func TestSaveBacksUpAndRoundTrips(t *testing.T) {
	s, path := loadFixture(t)
	s.Apply("/new/bin/basanite")
	backup, err := s.Save(path)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(backup); err != nil || string(b) != fixture {
		t.Errorf("the backup must hold the original bytes verbatim (err=%v)", err)
	}
	reloaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	reg := reloaded.Registered()
	if reg["MessageDisplay"] != "/new/bin/basanite display" {
		t.Errorf("registration did not survive the write: %v", reg)
	}
	if len(reg) != len(Hooks) {
		t.Errorf("want all %d hooks registered, got %v", len(Hooks), reg)
	}
}

func TestLoadMissingFileIsEmptyNotError(t *testing.T) {
	s, err := Load(filepath.Join(t.TempDir(), "nope.json"))
	if err != nil {
		t.Fatalf("a missing settings file is a fine starting point, got %v", err)
	}
	if len(s.Registered()) != 0 {
		t.Error("nothing should be registered in an empty file")
	}
	if changes := s.Apply("/bin/basanite"); len(changes) != len(Hooks) {
		t.Errorf("want %d hooks added, got %d", len(Hooks), len(changes))
	}
}

func TestLoadRejectsMalformedRatherThanClobbering(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	os.WriteFile(path, []byte("{not json"), 0o600)
	if _, err := Load(path); err == nil {
		t.Fatal("malformed settings must be an error — overwriting them loses the file")
	}
}

func TestIsBasaniteSub(t *testing.T) {
	cases := []struct {
		cmd, sub string
		want     bool
	}{
		{"/home/x/go/bin/basanite hook", "hook", true},
		{"basanite display", "display", true},
		{"/home/x/go/bin/basanite hook", "display", false},
		{"/usr/bin/basanite-other hook", "hook", false},
		{"/usr/bin/other basanite hook", "hook", false},
		{"basanite", "hook", false},
		{"/home/x/go/bin/demurrage run --sync -- '/home/x/go/bin/basanite hook'", "hook", true},
		{"demurrage run --async -- 'basanite display'", "display", true},
		{"demurrage run -- '/home/x/go/bin/basanite hook'", "hook", true},
		{"/home/x/go/bin/demurrage run --sync -- '/home/x/go/bin/basanite hook'", "display", false},
		{"demurrage run --sync -- '/usr/bin/other basanite hook'", "hook", false},
		{"if [ -x '/d/demurrage' ]; then '/d/demurrage' run --sync -- '/home/x/go/bin/basanite display'; else eval '/home/x/go/bin/basanite display'; fi", "display", true},
		{"if [ -x '/d/demurrage' ]; then '/d/demurrage' run --async -- 'basanite refresh'; else eval 'basanite refresh'; fi", "refresh", true},
		{"if [ -x '/d/demurrage' ]; then '/d/demurrage' run --sync -- 'basanite hook'; else eval 'basanite hook'; fi", "display", false},
		{"if [ -x '/d/demurrage' ]; then '/d/demurrage' run --sync -- 'basanite hook'; else eval 'basanite other'; fi", "hook", false},
		{"", "hook", false},
	}
	for _, c := range cases {
		if got := isBasaniteSub(c.cmd, c.sub); got != c.want {
			t.Errorf("isBasaniteSub(%q, %q) = %v, want %v", c.cmd, c.sub, got, c.want)
		}
	}
}

// demurrage wraps a hook as `demurrage run [--sync|--async] -- '<cmd>'`.
// A wrapped basanite hook must read as registered, be repointed in place
// with its wrapper kept, and come out on -uninstall.
const wrappedFixture = `{"hooks": {"UserPromptSubmit": [{"matcher": "", "hooks": [
  {"type": "command", "command": "/d/demurrage run --sync -- '/old/basanite hook'"}]}]}}`

func loadWrapped(t *testing.T) *Settings {
	t.Helper()
	s, _ := loadJSON(t, wrappedFixture)
	return s
}

func promptCommands(t *testing.T, s *Settings) []string {
	t.Helper()
	b, _ := s.Bytes()
	var got struct {
		Hooks map[string][]struct {
			Hooks []struct{ Command string } `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, g := range got.Hooks["UserPromptSubmit"] {
		for _, h := range g.Hooks {
			out = append(out, h.Command)
		}
	}
	return out
}

func TestWrappedHookIsRegistered(t *testing.T) {
	if _, ok := loadWrapped(t).Registered()["UserPromptSubmit"]; !ok {
		t.Fatal("a demurrage-wrapped basanite hook must count as registered")
	}
}

func TestApplyRepointsWrappedHookKeepingWrapper(t *testing.T) {
	s := loadWrapped(t)
	s.Apply("/new/basanite")
	cmds := promptCommands(t, s)
	want := "/d/demurrage run --sync -- '/new/basanite hook'"
	if len(cmds) != 1 || cmds[0] != want {
		t.Fatalf("UserPromptSubmit commands = %q, want exactly [%q]", cmds, want)
	}
}

func TestRemoveStripsWrappedHook(t *testing.T) {
	s := loadWrapped(t)
	s.Remove()
	if cmds := promptCommands(t, s); len(cmds) != 0 {
		t.Fatalf("wrapped hook survived -uninstall: %q", cmds)
	}
}

// The guarded shape demurrage writes now: the hook still runs when the
// demurrage binary is gone. It too must read as registered, keep its wrapper
// (both copies of the command) on a repoint, and come out on -uninstall.
const guardedFixture = `{"hooks": {"UserPromptSubmit": [{"matcher": "", "hooks": [
  {"type": "command", "command": "if [ -x '/d/demurrage' ]; then '/d/demurrage' run --sync -- '/old/basanite hook'; else eval '/old/basanite hook'; fi"}]}]}}`

func TestGuardedWrapper(t *testing.T) {
	s, _ := loadJSON(t, guardedFixture)
	if _, ok := s.Registered()["UserPromptSubmit"]; !ok {
		t.Fatal("a guarded demurrage-wrapped basanite hook must count as registered")
	}
	s.Apply("/new/basanite")
	want := "if [ -x '/d/demurrage' ]; then '/d/demurrage' run --sync -- '/new/basanite hook'; else eval '/new/basanite hook'; fi"
	if cmds := promptCommands(t, s); len(cmds) != 1 || cmds[0] != want {
		t.Fatalf("UserPromptSubmit commands = %q, want exactly [%q]", cmds, want)
	}
	s.Remove()
	if cmds := promptCommands(t, s); len(cmds) != 0 {
		t.Fatalf("guarded hook survived -uninstall: %q", cmds)
	}
}

func TestShWordEscapes(t *testing.T) {
	w, rest, ok := shWord(`'it'\''s here' tail`)
	if !ok || w != "it's here" || rest != " tail" {
		t.Fatalf("shWord = %q, %q, %v", w, rest, ok)
	}
}
