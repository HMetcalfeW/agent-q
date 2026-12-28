package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

func invoke(t *testing.T, stdin string, wantCode int, args ...string) string {
	t.Helper()
	var out, diagnostic bytes.Buffer
	code := run(args, strings.NewReader(stdin), &out, &diagnostic)
	if code != wantCode {
		t.Fatalf("%q exit = %d, want %d. stdout %q, stderr %q", args, code, wantCode, out.String(), diagnostic.String())
	}
	if wantCode != exitOK {
		if out.Len() != 0 || diagnostic.Len() == 0 {
			t.Fatalf("expected only stderr, stdout %q, stderr %q", out.String(), diagnostic.String())
		}
		return diagnostic.String()
	}
	if diagnostic.Len() != 0 {
		t.Fatalf("unexpected stderr %q", diagnostic.String())
	}
	return out.String()
}

func decodeResponse(t *testing.T, output string) response {
	t.Helper()
	var result response
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatalf("decode response %q: %v", output, err)
	}
	if result.Version != version {
		t.Fatalf("response version = %d, want %d", result.Version, version)
	}
	return result
}

func asked(t *testing.T, output string) question {
	t.Helper()
	q := decodeResponse(t, output).Question
	if q == nil || !q.valid() {
		t.Fatalf("invalid response question %+v", q)
	}
	return *q
}

func askArgs(project, task, id string, options ...string) []string {
	return append([]string{"ask", "--project", project, "--task", task, "--source", "codex", "--request-id", id}, options...)
}

func TestCLILifecycle(t *testing.T) {
	t.Setenv("AGENT_Q_HOME", privateFixtureDir(t))
	if got := invoke(t, "", exitOK, "list"); got != "No tracked questions.\n" {
		t.Fatalf("unexpected empty text output %q", got)
	}
	if got := invoke(t, "", exitOK, "list", "--json"); got != "{\"version\":1,\"questions\":[]}\n" {
		t.Fatalf("unexpected empty JSON output %q", got)
	}
	args := askArgs("demo", "draft", "q1", "--json", "Keep the outline?")
	first := asked(t, invoke(t, "", exitOK, args...))
	if first.Text != "Keep the outline?" || first.Status != statusOpen || first.requestKey != fixtureQuestion().requestKey {
		t.Fatalf("unexpected question %+v", first)
	}
	id := strings.TrimSpace(invoke(t, "", exitOK, askArgs("demo", "draft", "q1", first.Text)...))
	if id != first.ID {
		t.Fatalf("text replay ID %s, want %s", id, first.ID)
	}
	invoke(t, "", exitFailure, askArgs("demo", "draft", "q1", "Different wording?")...)
	second := asked(t, invoke(t, "", exitOK, askArgs("demo", "review", "q1", "--json", first.Text)...))
	if id == second.ID {
		t.Fatal("same wording under a different task received the same ID")
	}
	for _, cmd := range []string{"list", "show"} {
		args := []string{cmd, "--project", "demo", "--task", "draft"}
		if cmd == "show" {
			args = []string{cmd, id}
		}
		got := invoke(t, "", exitOK, args...)
		for _, piece := range []string{id, "demo/draft", "codex", first.CreatedAt.Format("2006-01-02T15:04:05"), "open", first.Text} {
			if !strings.Contains(got, piece) {
				t.Fatalf("%s text output omits %q", cmd, piece)
			}
		}
	}
	testClosures(t, first, second, args)
}

func testClosures(t *testing.T, first, second question, args []string) {
	t.Helper()
	closed := asked(t, invoke(t, "", exitOK, "resolve", "--json", first.ID))
	if closed.Status != statusResolved || closed.ClosedAt == nil {
		t.Fatalf("unexpected resolved record %+v", closed)
	}
	for _, call := range [][]string{{"resolve", "--json", first.ID}, {"show", "--json", first.ID}, args} {
		if q := asked(t, invoke(t, "", exitOK, call...)); !reflect.DeepEqual(q, closed) {
			t.Fatalf("closure replay changed record %+v, want %+v", q, closed)
		}
	}
	invoke(t, "", exitFailure, "cancel", first.ID)
	result := decodeResponse(t, invoke(t, "", exitOK, "list", "--json", "--project", "demo"))
	if result.Questions == nil || len(*result.Questions) != 1 || (*result.Questions)[0].ID != second.ID {
		t.Fatalf("unexpected open questions %+v", result)
	}
	cancelled := asked(t, invoke(t, "", exitOK, "cancel", "--json", second.ID))
	if cancelled.Status != statusCancelled || cancelled.ClosedAt == nil {
		t.Fatalf("unexpected cancelled record %+v", cancelled)
	}
	if got := invoke(t, "", exitOK, "cancel", second.ID); !strings.Contains(got, statusCancelled) {
		t.Fatalf("unexpected cancel text output %q", got)
	}
	invoke(t, "", exitFailure, "resolve", second.ID)
	result = decodeResponse(t, invoke(t, "", exitOK, "list", "--json", "--all"))
	if result.Questions == nil || len(*result.Questions) != 2 {
		t.Fatalf("unexpected history %+v", result)
	}
	if got := decodeResponse(t, invoke(t, "", exitOK, "delete", "--json", first.ID)); got.DeletedID != first.ID {
		t.Fatalf("deleted ID %q, want %q", got.DeletedID, first.ID)
	}
	for _, cmd := range []string{"show", "delete", "cancel", "resolve"} {
		invoke(t, "", exitFailure, cmd, first.ID)
		invoke(t, "", exitUsage, cmd, second.ID[:8])
	}
	if got := invoke(t, "", exitOK, "delete", second.ID); got != "Deleted "+second.ID+"\n" {
		t.Fatalf("unexpected delete text output %q", got)
	}
	fresh := asked(t, invoke(t, "", exitOK, args...))
	if fresh.ID == first.ID || fresh.Status != statusOpen {
		t.Fatalf("delete failed to free key %+v", fresh)
	}
}

func TestCLIUsageErrors(t *testing.T) {
	t.Setenv("AGENT_Q_HOME", privateFixtureDir(t))
	for _, tt := range []struct {
		name, stdin string
		args        []string
	}{
		{"no command", "", nil},
		{"unknown command", "", []string{"private-fixture"}},
		{"unknown flag", "", []string{"list", "--private-fixture"}},
		{"extra argument", "", []string{"list", "private-fixture"}},
		{"empty project", "", []string{"list", "--project", ""}},
		{"missing project before flag", "", []string{"list", "--project", "--all"}},
		{"missing task before flag", "", []string{"list", "--task", "--json"}},
		{"invalid task filter", "", []string{"list", "--task", "/private-fixture"}},
		{"missing labels", "", []string{"ask", "private-fixture"}},
		{"missing request ID", "", askArgs("demo", "draft", "", "private-fixture")},
		{"missing request ID before flag", "", askArgs("demo", "draft", "--json", "Keep the outline?")},
		{"missing source before flag", "", []string{"ask", "--project", "demo", "--task", "draft", "--source", "--json", "--request-id", "q1", "Keep the outline?"}},
		{"missing text", "", askArgs("demo", "draft", "q1")},
		{"extra text", "", askArgs("demo", "draft", "q1", "private-fixture", "wording")},
		{"non-printing text", "", askArgs("demo", "draft", "q1", "private-fixture\t")},
		{"absolute path", "", askArgs("demo", "draft", "q1", "Use /private-fixture?")},
		{"two input methods", "private-fixture", askArgs("demo", "draft", "q1", "--stdin", "wording")},
		{"stdin too long", strings.Repeat("private-fixture", 100), askArgs("demo", "draft", "q1", "--stdin")},
		{"stdin multi-line", "private-fixture\n\n", askArgs("demo", "draft", "q1", "--stdin")},
		{"missing ID", "", []string{"show", "--json"}},
		{"extra positional flag", "", []string{"show", strings.Repeat("a", 32), "--json"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := invoke(t, tt.stdin, exitUsage, tt.args...)
			if strings.Contains(got, "private-fixture") {
				t.Fatal("stderr echoed rejected input")
			}
		})
	}
}

func TestCLIRejectsFullPaths(t *testing.T) {
	for _, tt := range []struct{ name, text string }{
		{"redirect", "Write to >/tmp/private-fixture?"},
		{"agent mention", "Use @/tmp/private-fixture?"},
		{"guillemets", "Use «/tmp/private-fixture»?"},
		{"colon home", "Use path:~/private-fixture?"},
		{"colon Windows", `Use path:C:\private-fixture\outline?`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("AGENT_Q_HOME", privateFixtureDir(t))
			got := invoke(t, "", exitUsage, askArgs("demo", "draft", "q1", tt.text)...)
			if !strings.Contains(got, errQuestionPath.Error()) || strings.Contains(got, "private-fixture") {
				t.Fatal("expected a full-path diagnostic without the rejected input")
			}
			if result := decodeResponse(t, invoke(t, "", exitOK, "list", "--json", "--all")); result.Questions == nil || len(*result.Questions) != 0 {
				t.Fatal("rejected wording was saved")
			}
		})
	}
}

func TestCLIRequestKeyIndependence(t *testing.T) {
	t.Setenv("AGENT_Q_HOME", privateFixtureDir(t))
	seen := make(map[string]bool)
	for _, test := range []struct{ project, source string }{
		{"demo", "codex"}, {"demo", "other"}, {"sample", "codex"},
	} {
		q := asked(t, invoke(t, "", exitOK, "ask", "--json",
			"--project", test.project, "--task", "draft", "--source", test.source, "--request-id", "q1",
			"Keep the outline?"))
		if seen[q.ID] || q.Project != test.project || q.Source != test.source {
			t.Fatalf("key was not independent for %s/%s: %+v", test.project, test.source, q)
		}
		seen[q.ID] = true
	}
	filtered := decodeResponse(t, invoke(t, "", exitOK, "list", "--json", "--project", "demo"))
	if filtered.Questions == nil || len(*filtered.Questions) != 2 {
		t.Fatalf("expected two questions for demo, got %+v", filtered)
	}
	for _, q := range *filtered.Questions {
		if q.Project != "demo" {
			t.Fatalf("project filter returned %q", q.Project)
		}
	}
}

func TestCLIHyphenPrefixedLabels(t *testing.T) {
	t.Setenv("AGENT_Q_HOME", privateFixtureDir(t))
	args := []string{"ask", "--json", "--project=-demo", "--task=-draft", "--source=-codex", "--request-id=--json", "Keep the outline?"}
	q := asked(t, invoke(t, "", exitOK, args...))
	if q.Project != "-demo" || q.Task != "-draft" || q.Source != "-codex" || q.RequestID != "--json" {
		t.Fatalf("expected hyphen-prefixed labels, got %+v", q)
	}
	if replay := asked(t, invoke(t, "", exitOK, args...)); replay.ID != q.ID {
		t.Fatalf("replay ID %s, want %s", replay.ID, q.ID)
	}
	filtered := decodeResponse(t, invoke(t, "", exitOK, "list", "--json", "--project=-demo", "--task=-draft"))
	if filtered.Questions == nil || len(*filtered.Questions) != 1 || (*filtered.Questions)[0].ID != q.ID {
		t.Fatalf("expected the matching question, got %+v", filtered)
	}
}

func TestCLIStdinAndHelp(t *testing.T) {
	t.Setenv("AGENT_Q_HOME", "relative-store")
	for _, args := range [][]string{{"--help"}, {"help"}, {"ask", "--help"}} {
		if got := invoke(t, "", exitOK, args...); !strings.Contains(got, "agent-q ask") {
			t.Fatalf("help output missing usage %q", got)
		}
	}
	invoke(t, "", exitFailure, "list")
	t.Setenv("AGENT_Q_HOME", privateFixtureDir(t))
	for _, input := range []string{"-Keep the outline?", "-Keep the outline?\n", "-Keep the outline?\r\n"} {
		q := asked(t, invoke(t, input, exitOK, askArgs("demo", "draft", "q1", "--json", "--stdin")...))
		if q.Text != "-Keep the outline?" {
			t.Fatalf("stdin question = %q", q.Text)
		}
	}
	invoke(t, "", exitOK, askArgs("demo", "draft", "q1", "--", "-Keep the outline?")...)
}

type brokenIO struct{}

func (brokenIO) Read([]byte) (int, error)  { return 0, errors.New("input failure") }
func (brokenIO) Write([]byte) (int, error) { return 0, errors.New("output failure") }

func TestCLIIOError(t *testing.T) {
	tests := []struct {
		name      string
		args      []string
		in        io.Reader
		out       io.Writer
		code      int
		persisted int
	}{
		{"help", []string{"--help"}, nil, brokenIO{}, exitFailure, 0},
		{"read", askArgs("demo", "draft", "q1", "--stdin"), brokenIO{}, io.Discard, exitUsage, 0},
		{"write", askArgs("demo", "draft", "q1", "Keep the outline?"), nil, brokenIO{}, exitFailure, 1},
		{"list", []string{"list"}, nil, brokenIO{}, exitFailure, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("AGENT_Q_HOME", privateFixtureDir(t))
			if code := run(tt.args, tt.in, tt.out, io.Discard); code != tt.code {
				t.Fatalf("exit code %d, want %d", code, tt.code)
			}
			got := invoke(t, "", exitOK, "list", "--json")
			if result := decodeResponse(t, got); result.Questions == nil || len(*result.Questions) != tt.persisted {
				t.Fatalf("expected %d records, got %s", tt.persisted, got)
			}
		})
	}
}
