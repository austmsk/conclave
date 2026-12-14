package github

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// CommandName is a slash command the owner can issue on an issue. Its
// value is the wire name: the Temporal signal a command arrives on, and
// the word the commands table stores. Word is what the owner types and
// reads; the two differ only for CommandRetry.
type CommandName string

const (
	CommandApprove CommandName = "approve"
	CommandRevise  CommandName = "revise"
	CommandAsk     CommandName = "ask"
	CommandCancel  CommandName = "cancel"
	CommandStatus  CommandName = "status"
	// CommandRetry continues a run from needs_attention in the phase it
	// left. The owner types it as /continue; /retry is accepted as an
	// alias and never shown. Its value stays "retry", the wire name: runs
	// already waiting listen on the "retry" signal, and the commands
	// table's history is stored under it, so keeping it needs no version
	// gate and no migration.
	CommandRetry CommandName = "retry"
	CommandHelp  CommandName = "help"
)

// wordContinue is the word the owner types for CommandRetry.
const wordContinue = "continue"

// Word is the command as the owner types it, without the slash: what
// every reply, status comment and alert names. It is the wire name for
// every command except CommandRetry, which the owner types as /continue.
func (c CommandName) Word() string {
	if c == CommandRetry {
		return wordContinue
	}
	return string(c)
}

// commandOf maps a word the parser matched to its command. /continue and
// its alias /retry are both CommandRetry.
func commandOf(word string) CommandName {
	if word == wordContinue {
		return CommandRetry
	}
	return CommandName(word)
}

// ApproveMode is the execution mode /approve may name (FR-S13).
type ApproveMode string

const (
	ApproveDefault    ApproveMode = ""
	ApproveSequential ApproveMode = "sequential"
	ApproveParallel   ApproveMode = "parallel"
)

// Command is a parsed slash command.
type Command struct {
	Name CommandName
	// Mode and AcceptRisk are set only for /approve.
	Mode       ApproveMode
	AcceptRisk bool
	// Text is the feedback for /revise or the question for /ask.
	Text string
}

// ErrMalformedCommand reports a comment that starts with a command word
// but whose arguments do not fit it.
var ErrMalformedCommand = errors.New("malformed command")

// ParseCommand reads a comment body. ok reports whether the body is
// command-shaped: its first line starts at column 0 with a known command
// word. A command-shaped body with bad arguments returns ok and an error
// wrapping ErrMalformedCommand. Anything else, including a command in
// backticks, a quote, a code block, or indented, is not a command. Only
// the first line is ever read for a command word, so one comment carries
// at most one command, and platform text, which mentions commands only in
// backticks (NFR-U2a), never reads as one. /continue and /retry both
// parse to CommandRetry.
func ParseCommand(body string) (cmd Command, ok bool, err error) {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	first, rest, _ := strings.Cut(body, "\n")
	m := commandLine.FindStringSubmatch(first)
	if m == nil {
		return Command{}, false, nil
	}
	word, args, rest := m[1], m[2], strings.TrimSpace(rest)
	cmd = Command{Name: commandOf(word)}
	switch cmd.Name {
	case CommandApprove:
		if rest != "" {
			return cmd, true, fmt.Errorf("%w: /approve takes one line", ErrMalformedCommand)
		}
		cmd, err = parseApprove(cmd, args)
		return cmd, true, err
	case CommandRevise, CommandAsk:
		cmd.Text = strings.TrimSpace(args + "\n" + rest)
		if cmd.Text == "" {
			return cmd, true, fmt.Errorf("%w: /%s needs text", ErrMalformedCommand, word)
		}
		return cmd, true, nil
	default:
		if args != "" || rest != "" {
			return cmd, true, fmt.Errorf("%w: /%s takes no arguments", ErrMalformedCommand, word)
		}
		return cmd, true, nil
	}
}

// commandLine matches a command word at column 0, alone or followed by
// whitespace and arguments. The word is exact and lowercase: /Approve,
// /approved and /continued are not commands. continue and retry are two
// spellings of CommandRetry; commandOf maps them.
var commandLine = regexp.MustCompile(`^/(approve|revise|ask|cancel|status|continue|retry|help)(?:[ \t]+(.*?))?[ \t]*$`)

// parseApprove reads /approve's arguments: at most one mode, and
// --accept-risk at most once. Errors name the rule broken, never the
// argument, so a log line carries no comment text.
func parseApprove(cmd Command, args string) (Command, error) {
	for _, arg := range strings.Fields(args) {
		switch {
		case arg == string(ApproveSequential) || arg == string(ApproveParallel):
			if cmd.Mode != ApproveDefault {
				return cmd, fmt.Errorf("%w: /approve takes one mode", ErrMalformedCommand)
			}
			cmd.Mode = ApproveMode(arg)
		case arg == "--accept-risk":
			if cmd.AcceptRisk {
				return cmd, fmt.Errorf("%w: /approve repeats --accept-risk", ErrMalformedCommand)
			}
			cmd.AcceptRisk = true
		default:
			return cmd, fmt.Errorf("%w: /approve has an unknown argument", ErrMalformedCommand)
		}
	}
	return cmd, nil
}
