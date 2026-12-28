package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

func processCommand(t *testing.T) func(...string) *exec.Cmd {
	t.Helper()
	root := t.TempDir()
	binary := filepath.Join(root, "agent-q")
	build := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "-o", binary, ".")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build agent-q: %v\n%s", err, output)
	}
	home := filepath.Join(root, "store")
	return func(args ...string) *exec.Cmd {
		cmd := exec.Command(binary, args...)
		cmd.Env = append(cmd.Environ(), "AGENT_Q_HOME="+home)
		return cmd
	}
}

func TestProcessClosedStdout(t *testing.T) {
	command := processCommand(t)
	args := askArgs("demo", "draft", "q1", "Keep the outline?")
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	var diagnostic bytes.Buffer
	cmd := command(args...)
	cmd.Stdout, cmd.Stderr = writer, &diagnostic
	err = cmd.Run()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != exitFailure {
		t.Fatalf("ask with closed stdout: %v, want exit %d (stderr %q)", err, exitFailure, diagnostic.String())
	}
	if !strings.Contains(diagnostic.String(), "could not write output") {
		t.Fatalf("missing output failure diagnostic: %q", diagnostic.String())
	}
	listed, err := command("list", "--json").CombinedOutput()
	if err != nil {
		t.Fatalf("list after failed acknowledgment: %v (%s)", err, listed)
	}
	items := decodeResponse(t, string(listed)).Questions
	if items == nil || len(*items) != 1 || !validID((*items)[0].ID) {
		t.Fatalf("expected one saved question with a valid ID, got %s", listed)
	}
	retry, err := command(args...).CombinedOutput()
	if err != nil || strings.TrimSpace(string(retry)) != (*items)[0].ID {
		t.Fatalf("retry did not return the saved ID: %v (%s)", err, retry)
	}
}

func TestProcessRestartAndConcurrency(t *testing.T) {
	command := processCommand(t)
	start := make(chan struct{})
	type outcome struct {
		replay bool
		id     string
		err    error
	}
	const processes = 12
	results := make(chan outcome, processes)
	for i := range processes {
		go func() {
			<-start
			replay := i < processes/2
			task, id := "other", fmt.Sprintf("independent-%d", i)
			if replay {
				task, id = "draft", "q1"
			}
			out, err := command(askArgs("demo", task, id, "Keep the outline?")...).CombinedOutput()
			results <- outcome{replay: replay, id: strings.TrimSpace(string(out)), err: err}
		}()
	}
	close(start)
	replayID := ""
	allIDs := make(map[string]bool)
	for range processes {
		result := <-results
		if result.err != nil || !validID(result.id) {
			t.Errorf("concurrent ask: %v, output %q", result.err, result.id)
			continue
		}
		if result.replay {
			if replayID != "" && result.id != replayID {
				t.Errorf("replay returned %s, want %s", result.id, replayID)
			}
			replayID = result.id
		} else if allIDs[result.id] {
			t.Errorf("independent asks reused ID %s", result.id)
		}
		allIDs[result.id] = true
	}
	if t.Failed() {
		t.FailNow()
	}
	if len(allIDs) != processes/2+1 {
		t.Fatalf("unique IDs %d, want %d", len(allIDs), processes/2+1)
	}
	verifyRestart(t, command, replayID, allIDs)
	verifyConflicts(t, command)
}

func verifyRestart(t *testing.T, command func(...string) *exec.Cmd, replayID string, allIDs map[string]bool) {
	t.Helper()
	call := func(args ...string) string {
		t.Helper()
		output, err := command(args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v, output %q", args[0], err, output)
		}
		return string(output)
	}
	list := func(args ...string) []string {
		t.Helper()
		result := decodeResponse(t, call(append([]string{"list", "--json"}, args...)...))
		if result.Questions == nil {
			t.Fatal("JSON list is missing questions")
		}
		ids := make([]string, 0, len(*result.Questions))
		for _, q := range *result.Questions {
			ids = append(ids, q.ID)
		}
		sort.Strings(ids)
		return ids
	}
	if ids := list(); len(ids) != len(allIDs) {
		t.Fatalf("store lost concurrent writes: %v", ids)
	} else {
		for _, id := range ids {
			if !allIDs[id] {
				t.Fatalf("unexpected persisted ID %s", id)
			}
		}
	}
	second := strings.TrimSpace(call(askArgs("demo", "draft", "q2", "Use the sample title?")...))
	third := strings.TrimSpace(call(askArgs("demo", "draft", "q3", "Add a summary?")...))
	want := []string{second, third}
	sort.Strings(want)
	if ids := list("--project", "demo", "--task", "draft"); len(ids) != 3 {
		t.Fatalf("before resolution got %v, want three questions", ids)
	}
	if q := asked(t, call("resolve", "--json", replayID)); q.Status != statusResolved {
		t.Fatalf("resolve returned status %s", q.Status)
	}
	if ids := list("--project", "demo", "--task", "draft"); len(ids) != 2 || ids[0] != want[0] || ids[1] != want[1] {
		t.Fatalf("after resolution got %v, want %v", ids, want)
	}
	if ids := list("--all", "--project", "demo", "--task", "draft"); len(ids) != 3 {
		t.Fatalf("history after resolution got %v, want three questions", ids)
	}
}

type processResult struct {
	output string
	err    error
}

func runProcessPair(first, second *exec.Cmd) [2]processResult {
	firstResult := make(chan processResult, 1)
	go func() {
		out, err := first.CombinedOutput()
		firstResult <- processResult{string(out), err}
	}()
	out, err := second.CombinedOutput()
	return [2]processResult{<-firstResult, {string(out), err}}
}

func verifyConflicts(t *testing.T, command func(...string) *exec.Cmd) {
	t.Helper()
	ask := askArgs("demo", "race", "q1", "Keep the outline?")
	other := askArgs("demo", "race", "q1", "Use the sample title?")
	pair := runProcessPair(command(ask...), command(other...))
	winner := successfulProcess(t, pair, "different wording")
	id := strings.TrimSpace(pair[winner].output)
	if !validID(id) {
		t.Fatalf("expected an ID, got %q", id)
	}
	pair = runProcessPair(command("resolve", "--json", id), command("cancel", "--json", id))
	winner = successfulProcess(t, pair, "already")
	final := asked(t, pair[winner].output)
	wantStatus := []string{statusResolved, statusCancelled}
	if final.Status != wantStatus[winner] || final.ClosedAt == nil {
		t.Fatalf("unexpected winning closure: %+v", final)
	}
	winningAsk := ask
	if final.Text == "Use the sample title?" {
		winningAsk = other
	}
	pair = runProcessPair(command("delete", "--json", id), command(winningAsk...))
	if pair[0].err != nil || pair[1].err != nil || decodeResponse(t, pair[0].output).DeletedID != id {
		t.Fatalf("delete and replay should both succeed: %+v", pair)
	}
	replayID := strings.TrimSpace(pair[1].output)
	out, err := command("list", "--json", "--all", "--task", "race").CombinedOutput()
	if err != nil {
		t.Fatalf("list after delete and replay: %v (%s)", err, out)
	}
	state := decodeResponse(t, string(out))
	if state.Questions == nil {
		t.Fatal("history missing after delete and replay")
	}
	items := *state.Questions
	if replayID == id {
		if len(items) != 0 {
			t.Fatalf("replay before delete left history %+v", items)
		}
	} else if len(items) != 1 || items[0].ID != replayID || items[0].Status != statusOpen {
		t.Fatalf("replay after delete did not open a new question: %+v", items)
	}
}

func successfulProcess(t *testing.T, pair [2]processResult, message string) int {
	t.Helper()
	winner := 0
	if pair[0].err != nil {
		winner = 1
	}
	loser := pair[1-winner]
	if pair[winner].err != nil || loser.err == nil || !strings.Contains(loser.output, message) {
		t.Fatalf("expected one successful operation and %q, got %+v", message, pair)
	}
	return winner
}
