package agentrunner

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/answerbit-ai/answerbit-cli/internal/client"
	"github.com/answerbit-ai/answerbit-cli/internal/localagent"
)

const interactionPollInterval = 4 * time.Second

type interactionWaiter struct {
	mu      sync.Mutex
	waiters map[string]chan client.RunnerInteractionResponse
}

func newInteractionWaiter() *interactionWaiter {
	return &interactionWaiter{
		waiters: make(map[string]chan client.RunnerInteractionResponse),
	}
}

func (w *interactionWaiter) Register(interactionID string) (<-chan client.RunnerInteractionResponse, func()) {
	ch := make(chan client.RunnerInteractionResponse, 1)
	w.mu.Lock()
	w.waiters[interactionID] = ch
	w.mu.Unlock()
	cleanup := func() {
		w.mu.Lock()
		delete(w.waiters, interactionID)
		w.mu.Unlock()
	}
	return ch, cleanup
}

func (w *interactionWaiter) Deliver(interactionID string, payload json.RawMessage) {
	if interactionID == "" || len(payload) == 0 {
		return
	}
	var resp client.RunnerInteractionResponse
	if err := json.Unmarshal(payload, &resp); err != nil {
		return
	}
	w.mu.Lock()
	ch := w.waiters[interactionID]
	w.mu.Unlock()
	if ch != nil {
		select {
		case ch <- resp:
		default:
		}
	}
}

func (s *Service) makeInteractionHandler(taskID, taskToken string) localagent.InteractionHandler {
	return func(ctx context.Context, req localagent.InteractionRequest) (localagent.InteractionResponse, error) {
		pending, err := s.opts.Client.RequestTaskInteraction(ctx, taskID, taskToken, client.RunnerInteractionRequest{
			Kind:     req.Kind,
			Title:    req.Title,
			Prompt:   req.Prompt,
			ToolName: req.ToolName,
			Command:  req.Command,
			Options:  req.Options,
		})
		if err != nil {
			return localagent.InteractionResponse{}, fmt.Errorf("request cloud interaction: %w", err)
		}
		ch, cleanup := s.interactions.Register(pending.InteractionID)
		defer cleanup()

		pollTicker := time.NewTicker(interactionPollInterval)
		defer pollTicker.Stop()

		for {
			select {
			case resp := <-ch:
				return toLocalInteractionResponse(resp), nil
			case <-pollTicker.C:
				polled, pollErr := s.opts.Client.GetTaskInteractionResponse(ctx, taskID, taskToken, pending.InteractionID)
				if pollErr == nil && polled != nil {
					return toLocalInteractionResponse(*polled), nil
				}
			case <-ctx.Done():
				return localagent.InteractionResponse{}, ctx.Err()
			}
		}
	}
}

func toLocalInteractionResponse(resp client.RunnerInteractionResponse) localagent.InteractionResponse {
	return localagent.InteractionResponse{
		InteractionID:  resp.InteractionID,
		Decision:       resp.Decision,
		Answer:         resp.Answer,
		SelectedOption: resp.SelectedOption,
	}
}
