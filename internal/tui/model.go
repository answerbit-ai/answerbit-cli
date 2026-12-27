package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/answerbit-ai/answerbit-cli/internal/agui"
	"github.com/answerbit-ai/answerbit-cli/internal/client"
	"github.com/answerbit-ai/answerbit-cli/internal/mcpclient"
	"github.com/answerbit-ai/answerbit-cli/internal/output"
	"github.com/answerbit-ai/answerbit-cli/internal/runner"
	"github.com/answerbit-ai/answerbit-cli/internal/state"
)

const (
	mdFlushInterval = 120 * time.Millisecond
	toastDuration   = 3 * time.Second
)

// Internal Bubble Tea messages.
type (
	bootstrapMsg struct {
		workspace *client.WorkspaceData
		wsErr     error
		credits   *client.WorkspaceCreditsData
		credErr   error
	}

	creditsLoadedMsg struct {
		credits *client.WorkspaceCreditsData
		err     error
	}

	mcpToolsLoadedMsg struct {
		tools []mcpclient.Tool
		err   error
	}

	runFrameMsg struct {
		frame agui.Frame
	}

	runDeltaMsg struct {
		delta string
	}

	runInfoMsg struct {
		text string
	}

	runFinishedMsg struct {
		outcome *runner.Outcome
		err     error
	}

	mdFlushTickMsg time.Time
	clearToastMsg  struct{ seq int }
)

// Model is the sole top-level Bubble Tea v2 model for Answerbit's interactive TUI,
// following Charm Crush's single-model architecture with pure stateful sub-renderers.
type Model struct {
	ctx  context.Context
	opts Options
	st   Styles

	width  int
	height int
	ready  bool

	vp      viewport.Model
	input   textarea.Model
	spin    spinner.Model
	follow  bool
	mdDirty bool

	// Session state.
	workspaceName string
	brands        []client.WorkspaceBrand
	mcpTools      []mcpclient.Tool
	brandID       string
	brandName     string
	creditsLabel  string
	creditsAvail  *int64
	threadID      string
	totalTokens   int64
	turns         []*chatTurn
	promptHistory []string
	historyIdx    int

	// Active run streaming bridge.
	running   bool
	runCh     chan tea.Msg
	runCancel context.CancelFunc

	// UI affordances.
	expandThinking bool
	commands       []slashCommand
	slashMatches   []slashCommand
	slashSelected  int
	picker         *pickerModal
	pendingPrompt  string
	lastCtrlCAt    time.Time
	toast          string
	toastSeq       int
	systemNote     string
}

// NewModel initializes the interactive TUI model ready for tea.NewProgram.
func NewModel(ctx context.Context, opts Options) *Model {
	st := NewStyles()

	ta := textarea.New()
	ta.Prompt = "› "
	ta.Placeholder = "Ask Answerbit about brand visibility, citations, competitors… (or type /)"
	ta.ShowLineNumbers = false
	ta.DynamicHeight = true
	ta.MinHeight = 1
	ta.MaxHeight = 5
	ta.CharLimit = 32768
	ta.SetStyles(buildTextareaStyles(st))
	ta.Focus()

	sp := spinner.New(
		spinner.WithSpinner(spinner.MiniDot),
		spinner.WithStyle(st.Primary),
	)

	vp := viewport.New(viewport.WithWidth(80), viewport.WithHeight(20))
	vp.MouseWheelEnabled = true
	vp.MouseWheelDelta = 3

	m := &Model{
		ctx:        ctx,
		opts:       opts,
		st:         st,
		width:      100,
		height:     32,
		vp:         vp,
		input:      ta,
		spin:       sp,
		follow:     true,
		brandID:    strings.TrimSpace(opts.BrandID),
		threadID:   strings.TrimSpace(opts.ThreadID),
		historyIdx: -1,
		commands:   defaultSlashCommands(),
	}

	if m.brandID == "" && opts.Resolved.DefaultBrandID != "" {
		m.brandID = opts.Resolved.DefaultBrandID
	}
	if opts.InitialThread != nil {
		m.loadThreadRecord(opts.InitialThread)
	}
	return m
}

func buildTextareaStyles(st Styles) textarea.Styles {
	s := textarea.DefaultStyles(!st.Palette.IsLight)
	s.Focused.Prompt = st.Primary.Bold(true)
	s.Focused.Placeholder = st.Muted
	s.Focused.CursorLine = lipgloss.NewStyle()
	s.Blurred.Prompt = st.Muted
	s.Blurred.Placeholder = st.Muted
	s.Blurred.CursorLine = lipgloss.NewStyle()
	s.Cursor.Color = lipgloss.Color(st.Palette.Primary)
	return s
}

// Init kicks off async workspace/credits hydration and textarea cursor blink.
func (m *Model) Init() tea.Cmd {
	cmds := []tea.Cmd{textarea.Blink}
	if m.opts.Client != nil {
		cmds = append(cmds, m.bootstrapCmd())
	}
	return tea.Batch(cmds...)
}

func (m *Model) bootstrapCmd() tea.Cmd {
	apiClient := m.opts.Client
	parentCtx := m.ctx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(parentCtx, 15*time.Second)
		defer cancel()
		wsResp, wsErr := apiClient.GetWorkspace(ctx)
		credResp, credErr := apiClient.GetWorkspaceCredits(ctx)
		msg := bootstrapMsg{wsErr: wsErr, credErr: credErr}
		if wsErr == nil {
			d := wsResp.Data
			msg.workspace = &d
		}
		if credErr == nil {
			c := credResp.Data
			msg.credits = &c
		}
		return msg
	}
}

func (m *Model) refreshCreditsCmd() tea.Cmd {
	if m.opts.Client == nil {
		return nil
	}
	apiClient := m.opts.Client
	parentCtx := m.ctx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(parentCtx, 10*time.Second)
		defer cancel()
		resp, err := apiClient.GetWorkspaceCredits(ctx)
		if err != nil {
			return creditsLoadedMsg{err: err}
		}
		d := resp.Data
		return creditsLoadedMsg{credits: &d}
	}
}

func (m *Model) handleBootstrap(msg bootstrapMsg) {
	if msg.wsErr == nil && msg.workspace != nil {
		m.workspaceName = msg.workspace.Workspace.Name
		m.brands = msg.workspace.Brands
		if m.brandID == "" && len(m.brands) == 1 {
			m.brandID = m.brands[0].ID
		}
		m.resolveBrandName()
	} else if msg.wsErr != nil {
		m.systemNote = "Could not load workspace: " + msg.wsErr.Error()
	}
	if msg.credErr == nil && msg.credits != nil {
		m.applyCreditsData(msg.credits)
	}
}

func (m *Model) applyCreditsData(data *client.WorkspaceCreditsData) {
	if data == nil {
		return
	}
	if data.WorkspaceCredits != nil {
		avail := data.WorkspaceCredits.Available
		m.creditsAvail = &avail
		m.creditsLabel = fmt.Sprintf("%s available", output.FormatCommas(avail))
		if data.WorkspaceCredits.Frozen > 0 {
			m.creditsLabel += fmt.Sprintf(" (%s frozen)", output.FormatCommas(data.WorkspaceCredits.Frozen))
		}
		return
	}
	if len(data.Brands) > 0 {
		m.creditsLabel = fmt.Sprintf("brand-scoped (%d brands)", len(data.Brands))
	}
}

func (m *Model) resolveBrandName() {
	m.brandName = ""
	for _, b := range m.brands {
		if b.ID == m.brandID {
			m.brandName = b.Name
			return
		}
	}
}

func (m *Model) brandDisplayLabel() string {
	if m.brandID == "" {
		return ""
	}
	if m.brandName != "" {
		return m.brandName
	}
	return m.brandID
}

func (m *Model) loadThreadRecord(rec *state.ThreadRecord) {
	if rec == nil {
		return
	}
	m.threadID = rec.ThreadID
	if rec.BrandID != "" {
		m.brandID = rec.BrandID
	}
	m.turns = nil
	for i := 0; i < len(rec.Messages); i++ {
		msg := rec.Messages[i]
		if msg.Role != "user" {
			continue
		}
		assistant := ""
		if i+1 < len(rec.Messages) && rec.Messages[i+1].Role == "assistant" {
			assistant = rec.Messages[i+1].Content
			i++
		}
		m.turns = append(m.turns, newCompletedTurn(msg.Content, assistant))
	}
}

func (m *Model) activeTurn() *chatTurn {
	if len(m.turns) == 0 {
		return nil
	}
	return m.turns[len(m.turns)-1]
}

func (m *Model) latestAnswer() string {
	for i := len(m.turns) - 1; i >= 0; i-- {
		if ans := strings.TrimSpace(m.turns[i].Answer.String()); ans != "" {
			return ans
		}
	}
	return ""
}

func (m *Model) syncSlashMatches() {
	m.slashMatches = filterSlashCommands(m.commands, m.input.Value())
	if m.slashSelected >= len(m.slashMatches) {
		m.slashSelected = 0
	}
}

func (m *Model) showToast(text string) tea.Cmd {
	m.toast = text
	m.toastSeq++
	seq := m.toastSeq
	return tea.Tick(toastDuration, func(time.Time) tea.Msg {
		return clearToastMsg{seq: seq}
	})
}

func (m *Model) resetConversation() tea.Cmd {
	m.threadID = ""
	m.turns = nil
	m.totalTokens = 0
	m.systemNote = ""
	m.follow = true
	m.refreshViewport()
	return m.showToast("Started a fresh conversation")
}

func shortID(id string) string {
	if len(id) <= 16 {
		return id
	}
	return id[:12] + "…"
}

func threadPreview(rec *state.ThreadRecord, maxRunes int) string {
	text := ""
	for i := len(rec.Messages) - 1; i >= 0; i-- {
		if rec.Messages[i].Role == "user" {
			text = rec.Messages[i].Content
			break
		}
	}
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return rec.ThreadID
	}
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text
	}
	return string(runes[:maxRunes-1]) + "…"
}
