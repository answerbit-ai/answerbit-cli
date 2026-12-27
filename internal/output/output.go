// Package output handles stdout/stderr separation, Charm terminal styling, Markdown rendering, and JSON output.
package output

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"text/tabwriter"

	"golang.org/x/term"

	"github.com/answerbit-ai/answerbit-cli/internal/client"
	"github.com/answerbit-ai/answerbit-cli/internal/exitcode"
)

const defaultTermWidth = 100

// IOStreams bundles the standard streams and terminal capabilities for a CLI command.
type IOStreams struct {
	In       io.Reader
	Out      io.Writer
	ErrOut   io.Writer
	IsInTTY  bool
	IsOutTTY bool
	IsErrTTY bool
	OutWidth int
}

// DefaultIOStreams returns IOStreams bound to the current process stdio.
func DefaultIOStreams() IOStreams {
	outTTY := isTerminal(os.Stdout)
	width := defaultTermWidth
	if outTTY {
		if w, _, err := term.GetSize(int(os.Stdout.Fd())); err == nil && w > 0 {
			width = w
		}
	}
	return IOStreams{
		In:       os.Stdin,
		Out:      os.Stdout,
		ErrOut:   os.Stderr,
		IsInTTY:  isTerminal(os.Stdin),
		IsOutTTY: outTTY,
		IsErrTTY: isTerminal(os.Stderr),
		OutWidth: width,
	}
}

func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return (info.Mode() & os.ModeCharDevice) != 0
}

// ColorEnabled reports whether ANSI styling is permitted on a stream per no-color.org.
func ColorEnabled(isTTY bool) bool {
	if !isTTY {
		return false
	}
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return false
	}
	return true
}

// WriteJSON encodes v as formatted JSON to w without HTML escaping.
func WriteJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// NewTabWriter creates a consistently spaced aligned writer for plain-text tables.
func NewTabWriter(w io.Writer) *tabwriter.Writer {
	return tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
}

// ErrorEnvelope is the structured JSON error object emitted to stderr when --json is enabled.
type ErrorEnvelope struct {
	Error ErrorPayload `json:"error"`
}

// ErrorPayload carries machine-readable error metadata for scripts and coding agents.
type ErrorPayload struct {
	Code         string `json:"code,omitempty"`
	ExitCode     int    `json:"exit_code"`
	Message      string `json:"message"`
	Hint         string `json:"hint,omitempty"`
	RequestID    string `json:"request_id,omitempty"`
	RetryAfterMS int64  `json:"retry_after_ms,omitempty"`
}

// WriteError formats err to streams.ErrOut as structured JSON (when jsonMode) or styled human text.
func WriteError(streams IOStreams, err error, jsonMode bool) {
	if err == nil {
		return
	}
	code := exitcode.FromError(err)
	hint := exitcode.HintFromError(err)
	payload := ErrorPayload{
		ExitCode: code,
		Message:  err.Error(),
		Hint:     hint,
	}
	var apiErr *client.APIError
	if errors.As(err, &apiErr) {
		payload.Code = apiErr.Code
		payload.RequestID = apiErr.RequestID
		if apiErr.RetryAfter > 0 {
			payload.RetryAfterMS = apiErr.RetryAfter.Milliseconds()
		}
	}

	if jsonMode {
		_ = WriteJSON(streams.ErrOut, ErrorEnvelope{Error: payload})
		return
	}
	theme := NewTheme(ColorEnabled(streams.IsErrTTY))
	_, _ = fmt.Fprintf(streams.ErrOut, "%s %s\n", theme.ErrorLabel(IconError+" error:"), payload.Message)
	if payload.Hint != "" {
		_, _ = fmt.Fprintf(streams.ErrOut, "  %s %s\n", theme.Subtle("hint:"), theme.Muted(payload.Hint))
	}
}
