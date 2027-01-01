package client

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// RequestTaskInteraction suspends a running task on the cloud server until the user responds.
func (c *Client) RequestTaskInteraction(
	ctx context.Context,
	taskID, taskToken string,
	req RunnerInteractionRequest,
) (*RunnerInteractionPending, error) {
	path := "/runner/v1/tasks/" + url.PathEscape(taskID) + "/interactions"
	headers := map[string]string{runnerTaskTokenHeader: taskToken}
	var env struct {
		Data RunnerInteractionPending `json:"data"`
	}
	if err := c.doJSON(ctx, http.MethodPost, path, req, headers, &env); err != nil {
		return nil, err
	}
	return &env.Data, nil
}

// GetTaskInteractionResponse polls the cloud server for a user's response to a pending interaction.
// Returns (nil, nil) when the user has not responded yet (HTTP 204).
func (c *Client) GetTaskInteractionResponse(
	ctx context.Context,
	taskID, taskToken, interactionID string,
) (*RunnerInteractionResponse, error) {
	path := "/runner/v1/tasks/" + url.PathEscape(taskID) +
		"/interactions/" + url.PathEscape(interactionID)
	headers := map[string]string{runnerTaskTokenHeader: taskToken}
	resp, err := c.doHTTPWithRetry(ctx, http.MethodGet, path, nil, "", headers)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent {
		return nil, nil
	}
	var env struct {
		Data RunnerInteractionResponse `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&env); err != nil {
		return nil, fmt.Errorf("decode interaction response: %w", err)
	}
	return &env.Data, nil
}
