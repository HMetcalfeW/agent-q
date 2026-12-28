package main

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestValidation(t *testing.T) {
	tests := []struct {
		name, value string
		validate    func(string) error
		valid       bool
	}{
		{"label", "Demo_1.-", validateProject, true},
		{"label at limit", strings.Repeat("a", 64), validateProject, true},
		{"long label", strings.Repeat("a", 65), validateProject, false},
		{"empty label", "", validateProject, false},
		{"label path", "/demo", validateProject, false},
		{"label control", "hello\nworld", validateProject, false},
		{"label Unicode", "préface", validateProject, false},
		{"blank text", " \u00a0 ", validateText, false},
		{"text at limit", strings.Repeat("示", 320), validateText, true},
		{"long text", strings.Repeat("示", 321), validateText, false},
		{"invalid UTF-8", "\xff", validateText, false},
		{"escaped control", "Pick title?\x1b", validateText, false},
		{"newline", "Pick title?\nPick order?", validateText, false},
		{"absolute POSIX path", "Use /sample/outline?", validateNewQuestion, false},
		{"home path", "Use ~/sample/outline?", validateNewQuestion, false},
		{"Windows path", "Use \"C:\\sample\\outline\"?", validateNewQuestion, false},
		{"UNC path", "Use \\\\example\\draft?", validateNewQuestion, false},
		{"file URI", "Use file:///sample/outline?", validateNewQuestion, false},
		{"file authority", "Use FILE://example/outline?", validateNewQuestion, false},
		{"colon path", "Use path:/sample/outline?", validateNewQuestion, false},
		{"underscore colon path", "Use output_dir:/sample/outline?", validateNewQuestion, false},
		{"shell redirect path", "Write to >/tmp/sample?", validateNewQuestion, false},
		{"unspaced redirect path", "log >/Users/x/out", validateNewQuestion, false},
		{"shell append path", "Append to 2>>/tmp/sample?", validateNewQuestion, false},
		{"agent path mention", "Use @/Users/x/plan?", validateNewQuestion, false},
		{"guillemets around path", "Use «/tmp/sample»?", validateNewQuestion, false},
		{"colon Windows path", `Use path:C:\sample\outline?`, validateNewQuestion, false},
		{"colon Windows slash path", "Use output_dir:C:/sample/outline?", validateNewQuestion, false},
		{"colon home path", "Use path:~/x?", validateNewQuestion, false},
		{"quoted absolute path", `Use "/tmp/sample"?`, validateNewQuestion, false},
		{"backticked absolute path", "Use `/tmp/sample`?", validateNewQuestion, false},
		{"quoted path as alternative", `Use "draft"/"/tmp/sample"?`, validateNewQuestion, false},
		{"quoted root path", `Use "/"?`, validateNewQuestion, false},
		{"Markdown path", "Use **/sample/outline**?", validateNewQuestion, false},
		{"underscored Markdown path", "Use _/sample/outline_?", validateNewQuestion, false},
		{"route", "Keep the /login route?", validateNewQuestion, false},
		{"root path", " / ", validateNewQuestion, false},
		{"URL", "Use https://example.com/outline?", validateNewQuestion, true},
		{"URL with port", "Use http://example.com:8080/outline?", validateNewQuestion, true},
		{"Markdown URL", "Use **https://example.com/draft_/outline**?", validateNewQuestion, true},
		{"guillemets around URL", "Use «https://example.com/outline»?", validateNewQuestion, true},
		{"URL with colon and drive-like segment", "Use https://example.com/path:C:/outline?", validateNewQuestion, true},
		{"URL with at-sign segment", "Use https://example.com/sample@/outline?", validateNewQuestion, true},
		{"backticked alternatives", "Use `json`/`yaml`?", validateNewQuestion, true},
		{"quoted alternatives", `Accept "yes"/"no"?`, validateNewQuestion, true},
		{"comparison", "Is draft>review/outline?", validateNewQuestion, true},
		{"colon relative path", "Use path:sample/outline?", validateNewQuestion, true},
		{"slash", "Use draft/review?", validateNewQuestion, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.validate(tt.value); (err == nil) != tt.valid {
				t.Fatalf("valid = %t, want %t (error %v)", err == nil, tt.valid, err)
			}
		})
	}
}

func validateProject(value string) error {
	return validateLabel("--project", value)
}

func validateNewQuestion(value string) error {
	current := state{Version: version}
	_, _, err := current.ask(fixtureQuestion().requestKey, value)
	return err
}

func fixtureQuestion() question {
	return question{
		requestKey: requestKey{Project: "demo", Task: "draft", Source: "codex", RequestID: "q1"},
		ID:         strings.Repeat("a", 32),
		Text:       "Keep the outline?",
		Status:     statusOpen,
		CreatedAt:  time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}
}

func TestListOrdering(t *testing.T) {
	a := fixtureQuestion()
	b, c := a, a
	b.ID = strings.Repeat("b", 32)
	c.ID = strings.Repeat("c", 32)
	c.CreatedAt = c.CreatedAt.Add(-time.Second)
	current := state{Version: version, Questions: []question{b, c, a}}
	if got, want := current.list("", "", false), []question{c, a, b}; !reflect.DeepEqual(got, want) {
		t.Fatalf("list = %+v, want %+v", got, want)
	}
}

func TestRecordValidation(t *testing.T) {
	tests := []struct {
		name   string
		change func(*question)
		valid  bool
	}{
		{"open", func(_ *question) {}, true},
		{"legacy path text", func(q *question) { q.Text = "Use file:///sample/outline?" }, true},
		{"text at limit", func(q *question) { q.Text = strings.Repeat("示", 320) }, true},
		{"missing text", func(q *question) { q.Text = "" }, false},
		{"blank text", func(q *question) { q.Text = " \u00a0 " }, false},
		{"long text", func(q *question) { q.Text = strings.Repeat("示", 321) }, false},
		{"nonprintable text", func(q *question) { q.Text = "Pick\u200b title?" }, false},
		{"unsafe text", func(q *question) { q.Text = "Pick title?\x1b" }, false},
		{"unsafe key", func(q *question) { q.Source = "codex\n" }, false},
		{"path in project", func(q *question) { q.Project = "/demo" }, false},
		{"Unicode task", func(q *question) { q.Task = "préface" }, false},
		{"long request ID", func(q *question) { q.RequestID = strings.Repeat("a", 65) }, false},
		{"open with closure", func(q *question) { q.ClosedAt = &q.CreatedAt }, false},
		{"resolved", func(q *question) { q.Status, q.ClosedAt = statusResolved, &q.CreatedAt }, true},
		{"closed without timestamp", func(q *question) { q.Status = statusCancelled }, false},
		{"unknown status", func(q *question) { q.Status = "other" }, false},
		{"bad ID", func(q *question) { q.ID = strings.Repeat("z", 32) }, false},
		{"uppercase ID", func(q *question) { q.ID = strings.ToUpper(q.ID) }, false},
		{"zero timestamp", func(q *question) { q.CreatedAt = time.Time{} }, false},
		{"non-UTC timestamp", func(q *question) {
			q.CreatedAt = q.CreatedAt.In(time.FixedZone("fixture", 3600))
		}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q := fixtureQuestion()
			tt.change(&q)
			if q.valid() != tt.valid {
				t.Fatalf("record validity = %t, want %t", q.valid(), tt.valid)
			}
		})
	}
}
