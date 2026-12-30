package client

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"time"
)

const maxAttachmentDownloadBytes = 25 << 20

// KnowledgeDocView mirrors a personal Agent Knowledge document on Answerbit.
type KnowledgeDocView struct {
	DocID        string    `json:"doc_id"`
	TeamID       int64     `json:"team_id,omitempty"`
	BrandID      int64     `json:"brand_id,omitempty"`
	ProjectID    string    `json:"project_id,omitempty"`
	Title        string    `json:"title"`
	Category     string    `json:"category"`
	Tags         []string  `json:"tags,omitempty"`
	Content      string    `json:"content"`
	ContentBytes int32     `json:"content_bytes"`
	Source       string    `json:"source"`
	Version      int32     `json:"version"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// CreateKnowledgeRequest creates a personal Agent Knowledge document.
type CreateKnowledgeRequest struct {
	ProjectID string   `json:"project_id,omitempty"`
	Title     string   `json:"title"`
	Category  string   `json:"category,omitempty"`
	Tags      []string `json:"tags,omitempty"`
	Content   string   `json:"content"`
	Source    string   `json:"source,omitempty"`
}

// UpdateKnowledgeRequest updates a personal Agent Knowledge document with optimistic locking.
type UpdateKnowledgeRequest struct {
	Title           string   `json:"title,omitempty"`
	Category        string   `json:"category,omitempty"`
	Tags            []string `json:"tags,omitempty"`
	ReplaceTags     bool     `json:"replace_tags,omitempty"`
	Content         *string  `json:"content,omitempty"`
	Source          string   `json:"source,omitempty"`
	ExpectedVersion int32    `json:"expected_version,omitempty"`
}

// RequestTaskInteraction suspends a running task on the cloud server until the user responds.
func (c *Client) RequestTaskInteraction(
	ctx context.Context,
	taskID, taskToken string,
	req RunnerInteractionRequest,
) (*RunnerInteractionPending, error) {
	path := "/api/v1/runners/tasks/" + url.PathEscape(taskID) + "/interactions"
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
	path := "/api/v1/runners/tasks/" + url.PathEscape(taskID) +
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

// DownloadTaskAttachment streams a task-bound attachment to destPath with 0600 permissions.
func (c *Client) DownloadTaskAttachment(
	ctx context.Context,
	taskID, taskToken, attachmentID, destPath string,
) error {
	path := "/api/v1/runners/tasks/" + url.PathEscape(taskID) +
		"/attachments/" + url.PathEscape(attachmentID)
	headers := map[string]string{runnerTaskTokenHeader: taskToken}
	resp, err := c.doHTTPWithRetry(ctx, http.MethodGet, path, nil, "", headers)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	f, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("create attachment temp file: %w", err)
	}
	defer f.Close()
	if _, err := io.Copy(f, io.LimitReader(resp.Body, maxAttachmentDownloadBytes)); err != nil {
		return fmt.Errorf("write attachment file: %w", err)
	}
	return nil
}

// ListKnowledge lists personal Agent Knowledge documents for the authenticated user.
func (c *Client) ListKnowledge(
	ctx context.Context,
	projectID, category, keyword string,
	includeGlobal bool,
	limit int,
) ([]KnowledgeDocView, error) {
	q := url.Values{}
	if projectID != "" {
		q.Set("project_id", projectID)
	}
	if includeGlobal {
		q.Set("include_global", "true")
	}
	if category != "" {
		q.Set("category", category)
	}
	if keyword != "" {
		q.Set("keyword", keyword)
	}
	if limit > 0 {
		q.Set("limit", fmt.Sprintf("%d", limit))
	}
	path := "/api/v1/runners/knowledge"
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var env struct {
		Data struct {
			Docs []KnowledgeDocView `json:"docs"`
		} `json:"data"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, nil, &env); err != nil {
		return nil, err
	}
	return env.Data.Docs, nil
}

// GetKnowledge fetches one personal Agent Knowledge document by ID.
func (c *Client) GetKnowledge(ctx context.Context, docID string) (*KnowledgeDocView, error) {
	var env struct {
		Data KnowledgeDocView `json:"data"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/v1/runners/knowledge/"+url.PathEscape(docID), nil, nil, &env); err != nil {
		return nil, err
	}
	return &env.Data, nil
}

// CreateKnowledge creates one personal Agent Knowledge document.
func (c *Client) CreateKnowledge(ctx context.Context, req CreateKnowledgeRequest) (*KnowledgeDocView, error) {
	var env struct {
		Data KnowledgeDocView `json:"data"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v1/runners/knowledge", req, nil, &env); err != nil {
		return nil, err
	}
	return &env.Data, nil
}

// UpdateKnowledge updates an existing personal Agent Knowledge document.
func (c *Client) UpdateKnowledge(ctx context.Context, docID string, req UpdateKnowledgeRequest) (*KnowledgeDocView, error) {
	var env struct {
		Data KnowledgeDocView `json:"data"`
	}
	if err := c.doJSON(ctx, http.MethodPatch, "/api/v1/runners/knowledge/"+url.PathEscape(docID), req, nil, &env); err != nil {
		return nil, err
	}
	return &env.Data, nil
}

// DeleteKnowledge deletes one personal Agent Knowledge document.
func (c *Client) DeleteKnowledge(ctx context.Context, docID string) error {
	return c.doJSON(ctx, http.MethodDelete, "/api/v1/runners/knowledge/"+url.PathEscape(docID), nil, nil, nil)
}
