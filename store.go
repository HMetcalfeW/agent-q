package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"syscall"
	"unicode/utf8"
)

const (
	stateFile        = "questions.json"
	lockFile         = ".lock"
	pendingFile      = ".questions.pending"
	unicodeEscapeLen = len(`\u0000`)
)

var storedTimestamp = regexp.MustCompile(`^"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-]00:00)"$`)

type store struct {
	directory string
}

func locateStore() (store, error) {
	directory := os.Getenv("AGENT_Q_HOME")
	if directory == "" {
		configDir, err := os.UserConfigDir()
		if err != nil {
			return store{}, fmt.Errorf("locate user config directory: %w", err)
		}
		directory = filepath.Join(configDir, "agent-q")
	}
	if !filepath.IsAbs(directory) {
		return store{}, errors.New("data directory must be absolute")
	}
	return store{directory: filepath.Clean(directory)}, nil
}

func (s store) access(mutation bool, operation func(*state) (bool, error)) error {
	if mutation {
		return s.mutate(operation)
	}
	current, err := s.snapshot()
	if err != nil {
		return err
	}
	_, err = operation(&current)
	return err
}

func (s store) snapshot() (state, error) {
	if err := s.validateDirectory(); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return state{Version: version, Questions: []question{}}, nil
		}
		return state{}, err
	}
	lock, err := os.Lstat(filepath.Join(s.directory, lockFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return state{}, fmt.Errorf("inspect store lock: %w", err)
	}
	if err == nil && !isPrivateFile(lock.Mode()) {
		return state{}, errors.New("store lock must be a regular file with permissions 0600")
	}
	// Writers rename a complete file over the state. An open descriptor keeps
	// that snapshot even if a writer publishes another one while we read.
	return s.read()
}

func (s store) mutate(operation func(*state) (bool, error)) error {
	if err := makeStoreDirectory(s.directory); err != nil {
		return fmt.Errorf("create store directory: %w", err)
	}
	if err := s.validateDirectory(); err != nil {
		return err
	}
	lock, err := openPrivate(filepath.Join(s.directory, lockFile), syscall.O_RDWR|syscall.O_CREAT)
	if err != nil {
		return fmt.Errorf("open store lock: %w", err)
	}
	// The stable lock file remains on disk. Closing this handle releases the lock.
	defer func() { _ = lock.Close() }()
	for {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		return fmt.Errorf("lock store: %w", err)
	}
	if err := s.clearPendingWrite(); err != nil {
		return err
	}
	current, err := s.read()
	if err != nil {
		return err
	}
	changed, operationErr := operation(&current)
	if operationErr != nil && !errors.Is(operationErr, errMissing) {
		return operationErr
	}
	if changed {
		if err := s.write(current); err != nil {
			return err
		}
	}
	// A replay may follow a rename whose directory sync failed.
	if err := syncDirectory(s.directory); err != nil {
		return err
	}
	if err := syncDirectory(filepath.Dir(s.directory)); err != nil {
		return err
	}
	return operationErr
}

func (s store) validateDirectory() error {
	info, err := os.Lstat(s.directory)
	if err != nil {
		return fmt.Errorf("inspect store directory: %w", err)
	}
	if !info.IsDir() || info.Mode().Perm() != 0o700 {
		return errors.New("store directory must be a directory with permissions 0700")
	}
	return nil
}

func makeStoreDirectory(path string) error {
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	parent := filepath.Dir(path)
	if err := makeStoreDirectory(parent); err != nil {
		return err
	}
	// Check that we can open the parent for sync before leaving a new directory behind.
	dir, err := os.Open(parent)
	if err != nil {
		return fmt.Errorf("open store directory for sync: %w", err)
	}
	defer func() { _ = dir.Close() }()
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return syncOpenDirectory(dir)
}

func (s store) clearPendingWrite() error {
	path := filepath.Join(s.directory, pendingFile)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect pending state: %w", err)
	}
	if !isPrivateFile(info.Mode()) {
		return errors.New("pending state must be a regular file with permissions 0600")
	}
	if err := syscall.Unlink(path); err != nil {
		return fmt.Errorf("remove interrupted state: %w", err)
	}
	return syncDirectory(s.directory)
}

func openPrivate(path string, flags int) (*os.File, error) {
	descriptor, err := syscall.Open(path, flags|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(descriptor), path)
	info, err := file.Stat()
	if err == nil && isPrivateFile(info.Mode()) {
		return file, nil
	}
	_ = file.Close()
	if err != nil {
		return nil, err
	}
	return nil, errors.New("store file must be a regular file with permissions 0600")
}

func isPrivateFile(mode os.FileMode) bool {
	return mode.IsRegular() && mode.Perm() == 0o600
}

func (s store) read() (state, error) {
	file, err := openPrivate(filepath.Join(s.directory, stateFile), syscall.O_RDONLY)
	if errors.Is(err, os.ErrNotExist) {
		return state{Version: version, Questions: []question{}}, nil
	}
	if err != nil {
		return state{}, fmt.Errorf("open store state: %w", err)
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(file)
	if err != nil {
		return state{}, fmt.Errorf("read store state: %w", err)
	}
	return decodeState(data)
}

func decodeState(data []byte) (state, error) {
	corrupt := errors.New("store state is corrupt")
	if !utf8.Valid(data) || !validSurrogateEscapes(data) {
		return state{}, corrupt
	}
	members, ok := objectMembers(data)
	var storedVersion *int
	if !ok || json.Unmarshal(members["version"], &storedVersion) != nil || storedVersion == nil {
		return state{}, corrupt
	}
	if *storedVersion != version {
		return state{}, errors.New("store state has an unsupported version")
	}
	var records []json.RawMessage
	if len(members) != 2 || json.Unmarshal(members["questions"], &records) != nil || records == nil {
		return state{}, corrupt
	}
	current := state{Version: version, Questions: make([]question, 0, len(records))}
	ids := make(map[string]bool, len(records))
	keys := make(map[requestKey]bool, len(records))
	for _, record := range records {
		q, ok := decodeQuestion(record)
		if !ok || ids[q.ID] || keys[q.requestKey] {
			return state{}, corrupt
		}
		ids[q.ID] = true
		keys[q.requestKey] = true
		current.Questions = append(current.Questions, q)
	}
	return current, nil
}

// encoding/json replaces unpaired surrogates with U+FFFD. Inspect escapes
// first so the decoder handles syntax without silently changing stored text.
func validSurrogateEscapes(data []byte) bool {
	for {
		index := bytes.IndexByte(data, '\\')
		if index < 0 {
			return true
		}
		data = data[index:]
		value := escapedSurrogate(data)
		if value == 0 {
			data = data[min(2, len(data)):]
			continue
		}
		data = data[unicodeEscapeLen:]
		if value >= 0xdc00 || escapedSurrogate(data) < 0xdc00 {
			return false
		}
		data = data[unicodeEscapeLen:]
	}
}

func escapedSurrogate(data []byte) uint64 {
	if len(data) < unicodeEscapeLen || data[0] != '\\' || data[1] != 'u' {
		return 0
	}
	value, err := strconv.ParseUint(string(data[2:unicodeEscapeLen]), 16, 16)
	if err != nil || value < 0xd800 || value > 0xdfff {
		return 0
	}
	return value
}

func decodeQuestion(data []byte) (question, bool) {
	members, ok := objectMembers(data)
	if !ok {
		return question{}, false
	}
	// Check the v1 names before decoding into a struct, which accepts case aliases.
	for name := range members {
		switch name {
		case "id", "project", "task", "source", "request_id", "text", "status", "created_at", "closed_at":
		default:
			return question{}, false
		}
	}
	// time.Time decoding accepts non-RFC3339 forms and truncates excess precision.
	if !storedTimestamp.Match(members["created_at"]) {
		return question{}, false
	}
	if closed := members["closed_at"]; closed != nil && !bytes.Equal(closed, []byte("null")) && !storedTimestamp.Match(closed) {
		return question{}, false
	}
	var q question
	if err := json.Unmarshal(data, &q); err != nil || !q.valid() {
		return question{}, false
	}
	return q, true
}

// Read members individually because decoding into a map would overwrite duplicates.
func objectMembers(data []byte) (map[string]json.RawMessage, bool) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return nil, false
	}
	members := make(map[string]json.RawMessage)
	for decoder.More() {
		token, err := decoder.Token()
		name, ok := token.(string)
		if err != nil || !ok || members[name] != nil {
			return nil, false
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, false
		}
		members[name] = value
	}
	end, err := decoder.Token()
	if err != nil || end != json.Delim('}') {
		return nil, false
	}
	_, err = decoder.Token()
	return members, errors.Is(err, io.EOF)
}

func (s store) write(current state) error {
	path := filepath.Join(s.directory, pendingFile)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create temporary state: %w", err)
	}
	defer func() { _ = syscall.Unlink(path) }()
	// This new file must have the expected mode even under a restrictive umask.
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return fmt.Errorf("set temporary state permissions: %w", err)
	}
	if err := json.NewEncoder(file).Encode(current); err != nil {
		_ = file.Close()
		return fmt.Errorf("write temporary state: %w", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return fmt.Errorf("sync temporary state: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close temporary state: %w", err)
	}
	if err := os.Rename(path, filepath.Join(s.directory, stateFile)); err != nil {
		return fmt.Errorf("replace store state: %w", err)
	}
	return nil
}

func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open store directory for sync: %w", err)
	}
	defer func() { _ = dir.Close() }()
	return syncOpenDirectory(dir)
}

func syncOpenDirectory(dir *os.File) error {
	if err := dir.Sync(); err != nil {
		return fmt.Errorf("sync store directory: %w", err)
	}
	return nil
}
