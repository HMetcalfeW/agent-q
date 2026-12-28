package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	exitOK      = 0
	exitFailure = 1
	exitUsage   = 2
)

const usage = `Agent Q keeps short, manually tracked questions across sessions.

Usage
  agent-q ask [--json] --project LABEL --task LABEL --source LABEL --request-id LABEL TEXT
  agent-q ask [--json] --project LABEL --task LABEL --source LABEL --request-id LABEL --stdin
  agent-q list [--json] [--project LABEL] [--task LABEL] [--all]
  agent-q show [--json] ID
  agent-q resolve [--json] ID
  agent-q cancel [--json] ID
  agent-q delete [--json] ID

Use -- before positional text that starts with a hyphen.
The list command shows open questions by default. Use --all to include history.
Resolve and cancel only mark a question closed. Delete removes its record and retry key.
`

type command struct {
	name string
	key  requestKey
	id   string
	text string
	json bool
	all  bool
}

type response struct {
	Version   int         `json:"version"`
	Question  *question   `json:"question,omitempty"`
	Questions *[]question `json:"questions,omitempty"`
	DeletedID string      `json:"deleted_id,omitempty"`
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = io.WriteString(stderr, usage)
		return exitUsage
	}
	if len(args) == 1 && slices.Contains([]string{"help", "--help", "-h"}, args[0]) {
		return showHelp(stdout, stderr)
	}
	cmd, err := parseCommand(args, stdin)
	if errors.Is(err, flag.ErrHelp) {
		return showHelp(stdout, stderr)
	}
	if err != nil {
		return reportError(stderr, err, exitUsage)
	}
	location, err := locateStore()
	if err != nil {
		return reportError(stderr, err, exitFailure)
	}
	result := response{Version: version}
	mutation := cmd.name != "list" && cmd.name != "show"
	if err := location.access(mutation, func(current *state) (bool, error) {
		return cmd.execute(current, &result)
	}); err != nil {
		if errors.Is(err, errQuestionPath) {
			return reportError(stderr, err, exitUsage)
		}
		return reportError(stderr, err, exitFailure)
	}
	if err := cmd.print(stdout, result); err != nil {
		return reportError(stderr, errors.New("could not write output"), exitFailure)
	}
	return exitOK
}

func showHelp(stdout, stderr io.Writer) int {
	if _, err := io.WriteString(stdout, usage); err != nil {
		return reportError(stderr, errors.New("could not write help"), exitFailure)
	}
	return exitOK
}

func reportError(stderr io.Writer, err error, code int) int {
	_, _ = fmt.Fprintf(stderr, "agent-q: %s\n", err)
	if code == exitUsage {
		_, _ = fmt.Fprintln(stderr, "Run agent-q --help for usage.")
	}
	return code
}

func parseCommand(args []string, stdin io.Reader) (command, error) {
	cmd := command{name: args[0]}
	flags := flag.NewFlagSet(cmd.name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.BoolVar(&cmd.json, "json", false, "")
	fromStdin := false
	switch cmd.name {
	case "ask", "list":
		flags.StringVar(&cmd.key.Project, "project", "", "")
		flags.StringVar(&cmd.key.Task, "task", "", "")
		if cmd.name == "ask" {
			flags.StringVar(&cmd.key.Source, "source", "", "")
			flags.StringVar(&cmd.key.RequestID, "request-id", "", "")
			flags.BoolVar(&fromStdin, "stdin", false, "")
		} else {
			flags.BoolVar(&cmd.all, "all", false, "")
		}
	case "show", "resolve", "cancel", "delete":
	default:
		return command{}, errors.New("unknown command")
	}
	if err := requireLabelValues(args[1:]); err != nil {
		return command{}, err
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return command{}, err
		}
		return command{}, errors.New("invalid options")
	}
	switch cmd.name {
	case "ask":
		if err := cmd.key.validate(); err != nil {
			return command{}, err
		}
		text, err := questionText(flags.Args(), fromStdin, stdin)
		cmd.text = text
		return cmd, err
	case "list":
		return cmd, validateListOptions(flags)
	default:
		if flags.NArg() != 1 || !validID(flags.Arg(0)) {
			return command{}, errors.New("provide one full 32-character lowercase hexadecimal question ID")
		}
		cmd.id = flags.Arg(0)
		return cmd, nil
	}
}

func requireLabelValues(args []string) error {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" || arg == "-" || !strings.HasPrefix(arg, "-") {
			break
		}
		name, _, assigned := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-"), "=")
		switch name {
		case "h", "help":
			return nil
		case "project", "task", "source", "request-id":
			if assigned {
				continue
			}
			if i+1 == len(args) || strings.HasPrefix(args[i+1], "-") {
				return fmt.Errorf("--%s requires a label. Use --%s=LABEL for a label starting with a hyphen", name, name)
			}
			i++
		}
	}
	return nil
}

func validateListOptions(flags *flag.FlagSet) error {
	if flags.NArg() != 0 {
		return errors.New("list takes no positional arguments")
	}
	var err error
	flags.Visit(func(f *flag.Flag) {
		if err == nil && (f.Name == "project" || f.Name == "task") {
			err = validateLabel("--"+f.Name, f.Value.String())
		}
	})
	return err
}

func questionText(args []string, fromStdin bool, stdin io.Reader) (string, error) {
	var text string
	if fromStdin {
		if len(args) != 0 {
			return "", errors.New("provide question text through --stdin or as one argument")
		}
		const maxBytes = maxText*utf8.UTFMax + 2
		data, err := io.ReadAll(io.LimitReader(stdin, maxBytes+1))
		if err != nil {
			return "", errors.New("could not read question text from stdin")
		}
		if len(data) > maxBytes {
			return "", errors.New("question text must contain 1–320 printable UTF-8 characters")
		}
		text = strings.TrimSuffix(string(data), "\n")
		if len(text) < len(data) {
			text = strings.TrimSuffix(text, "\r")
		}
	} else {
		if len(args) != 1 {
			return "", errors.New("provide one question argument or use --stdin")
		}
		text = args[0]
	}
	return text, validateText(text)
}

func (cmd command) execute(current *state, result *response) (bool, error) {
	switch cmd.name {
	case "ask":
		q, changed, err := current.ask(cmd.key, cmd.text)
		result.Question = &q
		return changed, err
	case "list":
		items := current.list(cmd.key.Project, cmd.key.Task, cmd.all)
		result.Questions = &items
		return false, nil
	}
	index := current.index(cmd.id)
	if index < 0 {
		return false, errMissing
	}
	switch cmd.name {
	case "show":
		result.Question = &current.Questions[index]
		return false, nil
	case "delete":
		current.Questions = slices.Delete(current.Questions, index, index+1)
		result.DeletedID = cmd.id
		return true, nil
	default:
		status := statusResolved
		if cmd.name == "cancel" {
			status = statusCancelled
		}
		q, changed, err := current.close(index, status)
		result.Question = &q
		return changed, err
	}
}

func (cmd command) print(out io.Writer, result response) error {
	if cmd.json {
		return json.NewEncoder(out).Encode(result)
	}
	switch cmd.name {
	case "ask":
		_, err := fmt.Fprintln(out, result.Question.ID)
		return err
	case "delete":
		_, err := fmt.Fprintln(out, "Deleted", result.DeletedID)
		return err
	case "list":
		if len(*result.Questions) == 0 {
			_, err := fmt.Fprintln(out, "No tracked questions.")
			return err
		}
		for _, q := range *result.Questions {
			if err := printQuestion(out, q); err != nil {
				return err
			}
		}
		return nil
	default:
		return printQuestion(out, *result.Question)
	}
}

func printQuestion(out io.Writer, q question) error {
	_, err := fmt.Fprintf(out, "%s  %s  %s  %s/%s  %s  %s\n",
		q.ID, q.Status, q.CreatedAt.Format(time.RFC3339Nano), q.Project, q.Task, q.Source, q.Text)
	return err
}
