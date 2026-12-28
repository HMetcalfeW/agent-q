package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestStoreLocations(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AGENT_Q_HOME", "")
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", root)
	want := filepath.Join(root, "agent-q")
	if runtime.GOOS == "darwin" {
		want = filepath.Join(root, "Library", "Application Support", "agent-q")
	}
	got, err := locateStore()
	if err != nil || got.directory != want {
		t.Fatalf("default directory %q, error %v, want %q", got.directory, err, want)
	}
	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	if _, err := locateStore(); err == nil {
		t.Fatal("expected an error without a user config directory")
	}
}

func TestPrivateStore(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "config", "agent-q")
	t.Setenv("AGENT_Q_HOME", directory)
	invoke(t, "", exitOK, askArgs("demo", "draft", "q1", "Keep the outline?")...)
	assertMode(t, directory, 0o700)
	assertMode(t, filepath.Dir(directory), 0o700)
	lock := filepath.Join(directory, ".lock")
	lockBefore := assertMode(t, lock, 0o600)
	statePath := filepath.Join(directory, stateFile)
	invoke(t, "", exitOK, askArgs("demo", "draft", "q2", "Keep the heading?")...)
	assertMode(t, statePath, 0o600)
	if !os.SameFile(lockBefore, assertMode(t, lock, 0o600)) {
		t.Fatal("write replaced the stable lock")
	}
}

func TestReadCommandsDoNotInitializeStore(t *testing.T) {
	for _, existing := range []bool{false, true} {
		name := "missing directory"
		if existing {
			name = "empty directory"
		}
		t.Run(name, func(t *testing.T) {
			parent := filepath.Join(t.TempDir(), "config")
			directory := filepath.Join(parent, "agent-q")
			if existing {
				directory = privateFixtureDir(t)
			}
			t.Setenv("AGENT_Q_HOME", directory)

			list := decodeResponse(t, invoke(t, "", exitOK, "list", "--json"))
			if list.Questions == nil || len(*list.Questions) != 0 {
				t.Fatalf("expected an empty list, got %+v", list)
			}
			message := invoke(t, "", exitFailure, "show", fixtureQuestion().ID)
			if !strings.Contains(message, "question not found") {
				t.Fatalf("unexpected show diagnostic %q", message)
			}
			if !existing {
				assertAbsent(t, parent)
			}
			assertAbsent(t, filepath.Join(directory, ".lock"))
			assertAbsent(t, filepath.Join(directory, stateFile))
		})
	}
}

func TestReadCommandsWhileWriterHoldsLock(t *testing.T) {
	directory := privateFixtureDir(t)
	t.Setenv("AGENT_Q_HOME", directory)
	published := asked(t, invoke(t, "", exitOK, askArgs("demo", "draft", "q1", "--json", "Keep the outline?")...))
	path := filepath.Join(directory, stateFile)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(filepath.Join(directory, lockFile), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("hold writer lock: %v", err)
	}
	// Release the lock if a regressed read waits for it so the test can fail promptly.
	guard := time.AfterFunc(5*time.Second, func() { _ = lock.Close() })
	defer guard.Stop()
	list := decodeResponse(t, invoke(t, "", exitOK, "list", "--json")).Questions
	if list == nil || len(*list) != 1 || (*list)[0].ID != published.ID || (*list)[0].Text != published.Text {
		t.Fatalf("expected the published question in list, got %v", list)
	}
	if got := asked(t, invoke(t, "", exitOK, "show", "--json", published.ID)); got.ID != published.ID || got.Text != published.Text {
		t.Fatalf("expected the published question in show, got %+v", got)
	}
	if !guard.Stop() {
		t.Fatal("list and show did not finish while the writer held the lock")
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("reads changed the published state, read error %v", err)
	}
}

func TestRejectUnsafeStore(t *testing.T) {
	tests := []struct {
		name, diagnostic string
		setup            func(*testing.T, string) string
	}{
		{"nonprivate directory", "permissions 0700", func(t *testing.T, root string) string {
			if err := os.Chmod(root, 0o755); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { assertMode(t, root, 0o755) })
			return root
		}},
		{"directory symlink", "permissions 0700", func(t *testing.T, root string) string {
			link := filepath.Join(t.TempDir(), "link")
			if err := os.Symlink(root, link); err != nil {
				t.Fatal(err)
			}
			return link
		}},
		{"public state file", "open store state", func(t *testing.T, root string) string {
			writeFixture(t, filepath.Join(root, stateFile), []byte("{\"version\":1,\"questions\":[]}"), 0o644)
			return root
		}},
		{"public lock file", "store lock", func(t *testing.T, root string) string {
			lock := filepath.Join(root, ".lock")
			writeFixture(t, lock, []byte{}, 0o644)
			t.Cleanup(func() { assertMode(t, lock, 0o644) })
			return root
		}},
		{"state symlink", "open store state", func(t *testing.T, root string) string {
			if err := os.Symlink(filepath.Join(t.TempDir(), "absent"), filepath.Join(root, stateFile)); err != nil {
				t.Fatal(err)
			}
			return root
		}},
		{"lock symlink", "store lock", func(t *testing.T, root string) string {
			if err := os.Symlink(filepath.Join(t.TempDir(), "absent"), filepath.Join(root, ".lock")); err != nil {
				t.Fatal(err)
			}
			return root
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("AGENT_Q_HOME", tt.setup(t, privateFixtureDir(t)))
			for _, args := range [][]string{
				{"list", "--json"},
				{"show", fixtureQuestion().ID},
				askArgs("demo", "draft", "q1", "--json", "Keep the outline?"),
			} {
				if message := invoke(t, "", exitFailure, args...); !strings.Contains(message, tt.diagnostic) {
					t.Fatalf("%s returned unexpected error %q", args[0], message)
				}
			}
		})
	}
}

func assertAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be absent, stat error %v", filepath.Base(path), err)
	}
}

func assertMode(t *testing.T, path string, mode os.FileMode) os.FileInfo {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != mode {
		t.Fatalf("%s mode %04o, want %04o", filepath.Base(path), info.Mode().Perm(), mode)
	}
	return info
}

func writeFixture(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func privateFixtureDir(t *testing.T) string {
	t.Helper()
	directory := filepath.Join(t.TempDir(), "agent-q")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	return directory
}

func TestCorruptStorePreserved(t *testing.T) {
	record, err := json.Marshal(fixtureQuestion())
	if err != nil {
		t.Fatal(err)
	}
	storeWith := func(record string) string {
		return `{"version":1,"questions":[` + record + `]}`
	}
	addMember := func(member string) string {
		return strings.TrimSuffix(string(record), "}") + "," + member + "}"
	}
	withText := func(encoded string) string {
		return storeWith(strings.Replace(string(record), `"Keep the outline?"`, encoded, 1))
	}
	for _, tt := range []struct {
		name, content, errorText string
	}{
		{"empty file", "", "corrupt"},
		{"invalid encoding", "{\"version\":1,\"questions\":[],\"\xff\":0}", "corrupt"},
		{"invalid JSON", "{never-echo-fixture", "corrupt"},
		{"unexpected property", "{\"version\":1,\"questions\":[],\"never-echo-fixture\":false}", "corrupt"},
		{"unexpected trailing value", "{\"version\":1,\"questions\":[]} {}", "corrupt"},
		{"duplicate version", `{"version":2,"version":1,"questions":[]}`, "corrupt"},
		{"case alias version", `{"version":1,"Version":1,"questions":[]}`, "corrupt"},
		{"duplicate questions", `{"version":1,"questions":[{}],"questions":[]}`, "corrupt"},
		{"case alias questions", `{"version":1,"questions":[{}],"Questions":[]}`, "corrupt"},
		{"noncanonical questions", `{"version":1,"Questions":[]}`, "corrupt"},
		{"null questions", "{\"version\":1,\"questions\":null}", "corrupt"},
		{"invalid record", "{\"version\":1,\"questions\":[{}]}", "corrupt"},
		{"duplicate record member", storeWith(addMember(`"text":"Other wording?"`)), "corrupt"},
		{"escaped duplicate member", storeWith(addMember(`"\u0074ext":"Other wording?"`)), "corrupt"},
		{"case alias record member", storeWith(addMember(`"TEXT":"Other wording?"`)), "corrupt"},
		{"duplicate optional member", storeWith(addMember(`"closed_at":null,"closed_at":null`)), "corrupt"},
		{"object in timestamp", storeWith(addMember(`"closed_at":{"time":null,"time":null}`)), "corrupt"},
		{"invalid stored wording", withText(`"   "`), "corrupt"},
		{"unpaired high surrogate", withText(`"Outline \uD800?"`), "corrupt"},
		{"unpaired low surrogate", withText(`"Outline \udfff?"`), "corrupt"},
		{"reversed surrogate pair", withText(`"Outline \udc00\ud800?"`), "corrupt"},
		{"escaped low surrogate after high surrogate", withText(`"Outline \ud800\\udc00?"`), "corrupt"},
		{"invalid stored label", storeWith(strings.Replace(string(record), `"demo"`, `"/demo"`, 1)), "corrupt"},
		{"unsupported version", "{\"version\":2,\"questions\":[]}", "unsupported version"},
		{"future fields", "{\"version\":2,\"index\":{\"new\":true}}", "unsupported version"},
		{"missing version", "{\"questions\":[]}", "corrupt"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			directory := privateFixtureDir(t)
			t.Setenv("AGENT_Q_HOME", directory)
			path := filepath.Join(directory, stateFile)
			writeFixture(t, path, []byte(tt.content), 0o600)
			for _, args := range [][]string{
				{"list", "--json"},
				{"show", "--json", fixtureQuestion().ID},
				askArgs("demo", "draft", "q2", "--json", "Keep the outline?"),
			} {
				message := invoke(t, "", exitFailure, args...)
				if !strings.Contains(message, tt.errorText) || strings.Contains(message, "never-echo-fixture") {
					t.Fatalf("%s returned unexpected storage error %q", args[0], message)
				}
				if data, err := os.ReadFile(path); err != nil || string(data) != tt.content {
					t.Fatalf("%s changed the damaged store, read error %v", args[0], err)
				}
			}
		})
	}
}

func TestCorruptStoreTimestampsPreserved(t *testing.T) {
	q := fixtureQuestion()
	for _, tt := range []struct{ name, timestamp string }{
		{"too much precision", "2026-01-02T03:04:05.1234567895Z"},
		{"single-digit hour", "2026-01-02T3:04:05Z"},
		{"comma delimiter", "2026-01-02T03:04:05,1Z"},
		{"invalid date", "2026-02-30T03:04:05Z"},
	} {
		for _, field := range []string{"created_at", "closed_at"} {
			t.Run(field+"/"+tt.name, func(t *testing.T) {
				directory := privateFixtureDir(t)
				t.Setenv("AGENT_Q_HOME", directory)
				path := filepath.Join(directory, stateFile)
				record := q
				if field == "closed_at" {
					record.Status = statusResolved
					record.ClosedAt = &q.CreatedAt
				}
				data, err := json.Marshal(state{Version: version, Questions: []question{record}})
				if err != nil {
					t.Fatal(err)
				}
				prefix := `"` + field + `":"`
				original := prefix + q.CreatedAt.Format("2006-01-02T15:04:05Z07:00") + `"`
				content := strings.Replace(string(data), original, prefix+tt.timestamp+`"`, 1)
				if content == string(data) {
					t.Fatal("timestamp fixture was not applied")
				}
				writeFixture(t, path, []byte(content), 0o600)
				message := invoke(t, "", exitFailure, askArgs("demo", "draft", "q2", "Keep the outline?")...)
				if !strings.Contains(message, "corrupt") {
					t.Fatalf("unexpected storage error %q", message)
				}
				after, err := os.ReadFile(path)
				if err != nil || string(after) != content {
					t.Fatalf("damaged store was changed, read error %v", err)
				}
			})
		}
	}
}

func TestReadStoredUnicodeAndTimestamps(t *testing.T) {
	directory := privateFixtureDir(t)
	t.Setenv("AGENT_Q_HOME", directory)
	q := fixtureQuestion()
	q.Status = statusResolved
	q.ClosedAt = &q.CreatedAt
	data, err := json.Marshal(state{Version: version, Questions: []question{q}})
	if err != nil {
		t.Fatal(err)
	}
	content := strings.NewReplacer(
		`"Keep the outline?"`, `"Outline \uD83d\uDe00 \\ud800 � \ufffd?"`,
		`"created_at":"2026-01-02T03:04:05Z"`, `"created_at":"2026-01-02T03:04:05.123456789+00:00"`,
		`"closed_at":"2026-01-02T03:04:05Z"`, `"closed_at":"2026-01-02T03:04:06.1Z"`,
	).Replace(string(data))
	writeFixture(t, filepath.Join(directory, stateFile), []byte(content), 0o600)
	invoke(t, "", exitOK, askArgs("demo", "draft", "q2", "Keep my notes?")...)
	got := asked(t, invoke(t, "", exitOK, "show", "--json", q.ID))
	if got.Text != `Outline 😀 \ud800 � �?` || got.CreatedAt.Nanosecond() != 123456789 ||
		got.ClosedAt == nil || got.ClosedAt.Second() != 6 || got.ClosedAt.Nanosecond() != 100000000 {
		t.Fatalf("stored question changed: %+v", got)
	}
}

func TestRetainedTextWithUpdatedPathPolicy(t *testing.T) {
	directory := privateFixtureDir(t)
	t.Setenv("AGENT_Q_HOME", directory)
	q := fixtureQuestion()
	q.Text = "Use file:///sample/outline?"
	data, err := json.Marshal(state{Version: version, Questions: []question{q}})
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(directory, stateFile), data, 0o600)
	invoke(t, "", exitUsage, askArgs("demo", "draft", "q2", q.Text)...)
	for _, args := range [][]string{{"show", "--json", q.ID}, askArgs("demo", "draft", "q1", "--json", q.Text)} {
		if got := asked(t, invoke(t, "", exitOK, args...)); got.ID != q.ID || got.Text != q.Text {
			t.Fatalf("existing reminder changed: %+v", got)
		}
	}
	invoke(t, "", exitOK, "delete", q.ID)
}

func TestPendingWriteRecovery(t *testing.T) {
	directory := privateFixtureDir(t)
	t.Setenv("AGENT_Q_HOME", directory)
	args := askArgs("demo", "draft", "q1", "Keep the outline?")
	id := strings.TrimSpace(invoke(t, "", exitOK, args...))
	pending := filepath.Join(directory, pendingFile)
	unrelated := filepath.Join(directory, ".questions-fixture")
	writeFixture(t, pending, []byte("interrupted write"), 0o600)
	writeFixture(t, unrelated, []byte("unrelated fixture"), 0o600)
	list := decodeResponse(t, invoke(t, "", exitOK, "list", "--json"))
	if list.Questions == nil || len(*list.Questions) != 1 || (*list.Questions)[0].ID != id {
		t.Fatalf("expected the published question, got %+v", list)
	}
	if q := asked(t, invoke(t, "", exitOK, "show", "--json", id)); q.ID != id {
		t.Fatalf("show returned %s, want %s", q.ID, id)
	}
	if got, err := os.ReadFile(pending); err != nil || string(got) != "interrupted write" {
		t.Fatalf("read changed the pending state: %v", err)
	}
	if got := strings.TrimSpace(invoke(t, "", exitOK, args...)); got != id {
		t.Fatalf("ask retry returned %s, want %s", got, id)
	}
	assertAbsent(t, pending)
	if got, err := os.ReadFile(unrelated); err != nil || string(got) != "unrelated fixture" {
		t.Fatalf("unrelated file changed: %v", err)
	}
}

func TestCLIPersistenceErrorWithUnsafePendingFile(t *testing.T) {
	for _, test := range []struct {
		name  string
		setup func(*testing.T, string)
	}{
		{"directory", func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{"symlink", func(t *testing.T, path string) {
			if err := os.Symlink("unrelated", path); err != nil {
				t.Fatal(err)
			}
		}},
		{"public file", func(t *testing.T, path string) {
			writeFixture(t, path, []byte("fixture"), 0o644)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := privateFixtureDir(t)
			t.Setenv("AGENT_Q_HOME", directory)
			pending := filepath.Join(directory, pendingFile)
			test.setup(t, pending)
			invoke(t, "", exitOK, "list")
			diagnostic := invoke(t, "", exitFailure, askArgs("demo", "draft", "q1", "--json", "Keep the outline?")...)
			if !strings.Contains(diagnostic, "pending state") {
				t.Fatalf("unexpected error %q", diagnostic)
			}
			if _, err := os.Lstat(pending); err != nil {
				t.Fatalf("unexpected file at reserved path was removed: %v", err)
			}
			if _, err := os.Lstat(filepath.Join(directory, stateFile)); !os.IsNotExist(err) {
				t.Fatalf("state changed on failure: %v", err)
			}
		})
	}
}

func TestRetryAfterSyncFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires directory permissions to be enforced")
	}
	directory := privateFixtureDir(t)
	t.Setenv("AGENT_Q_HOME", directory)
	parent := filepath.Dir(directory)
	setParentMode := func(mode os.FileMode) {
		t.Helper()
		if err := os.Chmod(parent, mode); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { setParentMode(0o700) })
	uncertain := func(args ...string) {
		t.Helper()
		setParentMode(0o300) // Traversal works, but opening the parent for sync fails.
		message := invoke(t, "", exitFailure, args...)
		if !strings.Contains(message, "open store directory for sync") {
			t.Fatalf("unexpected error %q", message)
		}
	}
	ask := askArgs("demo", "draft", "q1", "--json", "Keep the outline?")
	uncertain(ask...)
	open := decodeResponse(t, invoke(t, "", exitOK, "list", "--json"))
	if open.Questions == nil || len(*open.Questions) != 1 {
		t.Fatal("expected one outcome after failed sync")
	}
	q := (*open.Questions)[0]
	setParentMode(0o700)
	if replay := asked(t, invoke(t, "", exitOK, ask...)); replay.ID != q.ID {
		t.Fatalf("ask replay created a different ID %s", replay.ID)
	}
	uncertain("resolve", "--json", q.ID)
	prior := asked(t, invoke(t, "", exitOK, "show", "--json", q.ID))
	setParentMode(0o700)
	if retry := asked(t, invoke(t, "", exitOK, "resolve", "--json", q.ID)); prior.ClosedAt == nil ||
		retry.ClosedAt == nil || !retry.ClosedAt.Equal(*prior.ClosedAt) {
		t.Fatal("resolve replay did not preserve the closure time")
	}
	uncertain("delete", "--json", q.ID)
	uncertain("delete", "--json", q.ID)
	setParentMode(0o700)
	if msg := invoke(t, "", exitFailure, "delete", "--json", q.ID); !strings.Contains(msg, "question not found") {
		t.Fatalf("unexpected stale delete error %q", msg)
	}
}

func TestRetryStoreCreationAfterParentOpenFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires directory permissions to be enforced")
	}
	grandparent := t.TempDir()
	parent := filepath.Join(grandparent, "config")
	directory := filepath.Join(parent, "agent-q")
	t.Setenv("AGENT_Q_HOME", directory)
	setGrandparentMode := func(mode os.FileMode) {
		t.Helper()
		if err := os.Chmod(grandparent, mode); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { setGrandparentMode(0o700) })
	setGrandparentMode(0o300)
	args := askArgs("demo", "draft", "q1", "--json", "Keep the outline?")
	for range 2 {
		message := invoke(t, "", exitFailure, args...)
		if !strings.Contains(message, "open store directory for sync") {
			t.Fatalf("unexpected error %q", message)
		}
	}
	if _, err := os.Stat(parent); !os.IsNotExist(err) {
		t.Fatalf("failed creation left a directory, stat error %v", err)
	}
	setGrandparentMode(0o700)
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	// Creation can proceed when only an existing ancestor above the immediate parent is unreadable.
	setGrandparentMode(0o300)
	first := asked(t, invoke(t, "", exitOK, args...))
	replay := asked(t, invoke(t, "", exitOK, args...))
	if first.ID != replay.ID {
		t.Fatalf("ask replay created a different ID %s", replay.ID)
	}
}

func TestDuplicateRecordsRejected(t *testing.T) {
	first := fixtureQuestion()
	for _, tt := range []struct {
		name, id, requestID string
	}{
		{"duplicate ID", first.ID, "q2"},
		{"duplicate key", strings.Repeat("b", 32), first.RequestID},
	} {
		t.Run(tt.name, func(t *testing.T) {
			second := first
			second.ID, second.RequestID = tt.id, tt.requestID
			data, err := json.Marshal(state{Version: version, Questions: []question{first, second}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := decodeState(data); err == nil {
				t.Fatal("duplicate record accepted")
			}
		})
	}
}

func TestFailedPersistenceCleansTemporaryFile(t *testing.T) {
	s := store{directory: privateFixtureDir(t)}
	// A conflicting directory forces rename to fail after the temporary file is written.
	target := filepath.Join(s.directory, stateFile)
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(target, "fixture")
	writeFixture(t, marker, []byte("keep"), 0o600)
	current := state{Version: version, Questions: []question{fixtureQuestion()}}
	if err := s.write(current); err == nil || !strings.Contains(err.Error(), "replace store state") {
		t.Fatalf("expected a replace failure, got %v", err)
	}
	files, err := os.ReadDir(s.directory)
	if err != nil || len(files) != 1 || files[0].Name() != stateFile {
		t.Fatalf("temporary file remained after failure, entries %v, error %v", files, err)
	}
	if data, err := os.ReadFile(marker); err != nil || !bytes.Equal(data, []byte("keep")) {
		t.Fatalf("original destination was altered, read error %v", err)
	}
}
