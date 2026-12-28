# Agent Q

Use Agent Q to save a question before a coding session ends. In the next session, check the local list to see what still needs an answer.

## Build and try it

From a checkout on macOS or Linux with Go 1.22 or later, build the binary.

```sh
go build -o agent-q .
```

To make `agent-q` available on your Mac's `PATH`, run `go install .` from the checkout and add the install directory to `PATH`. If `go env GOBIN` prints a directory, Go installs it there. Otherwise, use the `bin` directory under the first entry from `go env GOPATH`.

Save a question before ending the session. Run the examples in the same shell to reuse the temporary store and question ID.

```sh
demo_dir=$(mktemp -d)
id=$(AGENT_Q_HOME="$demo_dir" ./agent-q ask \
  --project importer --task csv-validation --source codex \
  --request-id duplicate-rows 'Should the importer skip duplicate rows or reject the file?')
```

When you return to the work, list the open questions. Resolve this one once you have an answer.

```sh
AGENT_Q_HOME="$demo_dir" ./agent-q list --project importer
AGENT_Q_HOME="$demo_dir" ./agent-q resolve "$id"
```

In text mode, `ask` prints the question ID. `list` shows open questions oldest first. Use `--project` and `--task` to filter by exact label and `--all` to include closed questions. Use `cancel ID` to close a question you no longer need and `show ID` to read any saved question. Commands that take an ID require all 32 lowercase hexadecimal characters. Run `./agent-q --help` for command syntax.

## Input and retries

Each `ask` takes four labels and one nonblank line of up to 320 printable UTF-8 characters. Each label takes 1 to 64 ASCII letters, digits or the characters `.`, `_` and `-`. Put flags before positional arguments. Use the `--project=-demo` form for a label that starts with a hyphen and place `--` before question text that starts with a hyphen.

Pass `--stdin` to `ask` in place of a text argument. It reads to EOF and removes one trailing LF or CRLF. Pipe the text from a local source to keep it out of shell history and command arguments.

Choose a stable request ID for each question. Reuse all four labels and the exact text to get the original ID, even after closing the question. Changing the text under the same labels returns an error.

If a write may have taken effect before reporting an error, repeat the same `ask`, `resolve` or `cancel` command. Repeating a closure preserves its timestamp. Trying the other closure command returns an error.

`delete ID` removes the record and frees its request key. The same `ask` can then create a question with a new ID. If a repeated delete reports `question not found`, the record is already absent.

## Script output

Put `--json` after the command name. Each successful command returns one JSON object on one line with `version` set to `1`.

| Command | Result field |
| --- | --- |
| `ask`, `show`, `resolve`, `cancel` | `question` |
| `list` | `questions`, with `[]` for an empty list |
| `delete` | `deleted_id` |

A question has `id`, `project`, `task`, `source`, `request_id`, `text`, `status` and `created_at`. Status is `open`, `resolved` or `cancelled`. Use `./agent-q show --json ID` to see the `request_id` and, for a closed question, `closed_at`. Timestamps use UTC RFC 3339 and may include fractional seconds.

Exit code `0` means success, including empty lists. Code `1` means a lookup, storage, output or state change failed. Code `2` means invalid usage or input. Errors go to stderr.

## Local storage

Agent Q is a standalone CLI. It does not read transcripts or deliver answers. It stores questions in plaintext in `questions.json` and rewrites the whole file on each change, so keep the list small.

On macOS the store is `~/Library/Application Support/agent-q`. On Linux it is `$XDG_CONFIG_HOME/agent-q` or, if `XDG_CONFIG_HOME` is unset, `~/.config/agent-q`. Set `AGENT_Q_HOME` to an absolute directory path to use a different store. The directory requires mode `0700`. The state and lock files require mode `0600`.

`list` and `show` read a complete published snapshot using only read access. With a fresh store, `list` returns an empty list and `show` reports that the question was not found. Saving, closing or deleting questions requires write access and may need approval in a sandbox.

Keep secrets and full paths out of labels and text. The path check can also reject slash commands and routes such as `/login`. Agent Q stores accepted text as supplied. Anyone who can act as your local user can read the store. Closed questions stay on disk until you delete them.

If Agent Q reports corrupt state, back up `questions.json` before repairing it or moving it out of the store.
