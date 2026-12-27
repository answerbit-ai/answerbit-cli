// Package tui implements Answerbit's interactive full-screen terminal workspace using Bubble Tea v2.
package tui

import (
	"context"

	tea "charm.land/bubbletea/v2"

	"github.com/answerbit-ai/answerbit-cli/internal/client"
	"github.com/answerbit-ai/answerbit-cli/internal/config"
	"github.com/answerbit-ai/answerbit-cli/internal/mcpclient"
	"github.com/answerbit-ai/answerbit-cli/internal/runner"
	"github.com/answerbit-ai/answerbit-cli/internal/state"
)

// Options configures an interactive Answerbit TUI session.
type Options struct {
	Version       string
	Resolved      config.Resolved
	Client        *client.Client
	MCPClient     *mcpclient.Client
	Runner        *runner.Service
	StateStore    *state.Store
	BrandID       string
	ThreadID      string
	InitialThread *state.ThreadRecord
}

// Run launches the full-screen interactive Answerbit TUI until the user exits.
func Run(ctx context.Context, opts Options) error {
	model := NewModel(ctx, opts)
	p := tea.NewProgram(model, tea.WithContext(ctx))
	_, err := p.Run()
	return err
}
