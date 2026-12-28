package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	version         = 1
	maxText         = 320
	idBytes         = 16
	statusOpen      = "open"
	statusResolved  = "resolved"
	statusCancelled = "cancelled"
	pathBoundary    = `(?:^|[\p{Z}(“‘«=\[<>{,;])`
	pathDecoration  = `[*_~]*@?`
)

var (
	labelPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	// Treat matching quotes around a slash as possible prose alternatives.
	slashPathPattern = regexp.MustCompile(pathBoundary + pathDecoration + `(?:/[^\p{Z}]|"/"|'/'|\x60/\x60)` +
		`|"` + pathDecoration + `/[^"\p{Z}]` +
		`|'` + pathDecoration + `/[^'\p{Z}]` +
		`|\x60` + pathDecoration + `/[^\x60\p{Z}]`)
	// A single slash after a label is path-like. Network URLs can use two.
	prefixedPathPattern = regexp.MustCompile(`(?:` + pathBoundary + `|["'\x60])` + pathDecoration +
		`(?:~/|[A-Za-z]:[/\\]|\\\\|(?i:file:)[/\\]|[^\p{Z}/:]+:(?:/([^/\p{Z}]|$)|~/|[A-Za-z]:[/\\]))`)
	errMissing      = errors.New("question not found")
	errQuestionPath = errors.New("question text must omit full paths")
)

type requestKey struct {
	Project   string `json:"project"`
	Task      string `json:"task"`
	Source    string `json:"source"`
	RequestID string `json:"request_id"`
}

type question struct {
	requestKey
	ID        string     `json:"id"`
	Text      string     `json:"text"`
	Status    string     `json:"status"`
	CreatedAt time.Time  `json:"created_at"`
	ClosedAt  *time.Time `json:"closed_at,omitempty"`
}

type state struct {
	Version   int        `json:"version"`
	Questions []question `json:"questions"`
}

func validateLabel(name, value string) error {
	if !labelPattern.MatchString(value) {
		return fmt.Errorf("%s must be 1–64 ASCII letters, digits, dots, underscores or hyphens", name)
	}
	return nil
}

func (key requestKey) validate() error {
	for _, field := range []struct{ name, value string }{
		{"--project", key.Project}, {"--task", key.Task},
		{"--source", key.Source}, {"--request-id", key.RequestID},
	} {
		if err := validateLabel(field.name, field.value); err != nil {
			return err
		}
	}
	return nil
}

func validateText(value string) error {
	if !utf8.ValidString(value) || strings.TrimSpace(value) == "" || utf8.RuneCountInString(value) > maxText {
		return errors.New("question text must contain 1–320 printable UTF-8 characters")
	}
	for _, char := range value {
		if !unicode.IsGraphic(char) {
			return errors.New("question text must contain only printable UTF-8 characters")
		}
	}
	return nil
}

func validID(id string) bool {
	if len(id) != 2*idBytes || strings.ToLower(id) != id {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func (q question) valid() bool {
	if !validID(q.ID) || !utcTime(q.CreatedAt) {
		return false
	}
	// Previously saved wording can contain paths and remains readable and deletable.
	if q.validate() != nil || validateText(q.Text) != nil {
		return false
	}
	switch q.Status {
	case statusOpen:
		return q.ClosedAt == nil
	case statusResolved, statusCancelled:
		return q.ClosedAt != nil && utcTime(*q.ClosedAt)
	default:
		return false
	}
}

func utcTime(t time.Time) bool {
	_, offset := t.Zone()
	return !t.IsZero() && offset == 0
}

func (s *state) index(id string) int {
	for i, q := range s.Questions {
		if q.ID == id {
			return i
		}
	}
	return -1
}

func (s *state) ask(key requestKey, text string) (question, bool, error) {
	for _, q := range s.Questions {
		if q.requestKey == key {
			if q.Text != text {
				return question{}, false, errors.New("request key already exists with different wording")
			}
			return q, false, nil
		}
	}
	if strings.TrimSpace(text) == "/" || slashPathPattern.MatchString(text) || prefixedPathPattern.MatchString(text) {
		return question{}, false, errQuestionPath
	}
	id, err := s.newID()
	if err != nil {
		return question{}, false, err
	}
	q := question{requestKey: key, ID: id, Text: text, Status: statusOpen, CreatedAt: time.Now().UTC()}
	s.Questions = append(s.Questions, q)
	return q, true, nil
}

func (s *state) newID() (string, error) {
	for {
		var bytes [idBytes]byte
		if _, err := rand.Read(bytes[:]); err != nil {
			return "", fmt.Errorf("generate question ID: %w", err)
		}
		id := hex.EncodeToString(bytes[:])
		if s.index(id) < 0 {
			return id, nil
		}
	}
}

func (s *state) list(project, task string, all bool) []question {
	items := make([]question, 0)
	for _, q := range s.Questions {
		if (project != "" && q.Project != project) || (task != "" && q.Task != task) || (!all && q.Status != statusOpen) {
			continue
		}
		items = append(items, q)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].CreatedAt.Equal(items[j].CreatedAt) {
			return items[i].ID < items[j].ID
		}
		return items[i].CreatedAt.Before(items[j].CreatedAt)
	})
	return items
}

func (s *state) close(index int, status string) (question, bool, error) {
	q := &s.Questions[index]
	if q.Status == status {
		return *q, false, nil
	}
	if q.Status != statusOpen {
		return question{}, false, fmt.Errorf("question is already %s", q.Status)
	}
	now := time.Now().UTC()
	q.Status = status
	q.ClosedAt = &now
	return *q, true, nil
}
