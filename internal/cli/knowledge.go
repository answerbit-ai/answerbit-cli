package cli

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/answerbit-ai/answerbit-cli/internal/client"
	"github.com/answerbit-ai/answerbit-cli/internal/config"
	"github.com/answerbit-ai/answerbit-cli/internal/exitcode"
	"github.com/answerbit-ai/answerbit-cli/internal/output"
)

func newKnowledgeCommand(f *Factory) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "knowledge",
		GroupID: groupCore,
		Short:   "Read and write your personal Answerbit Agent Knowledge documents",
	}
	cmd.AddCommand(
		newKnowledgeListCommand(f),
		newKnowledgeGetCommand(f),
		newKnowledgeCreateCommand(f),
		newKnowledgeUpdateCommand(f),
		newKnowledgeDeleteCommand(f),
	)
	return cmd
}

func newKnowledgeListCommand(f *Factory) *cobra.Command {
	var (
		projectID     string
		category      string
		keyword       string
		includeGlobal bool
		limit         int
	)
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List personal Agent Knowledge documents",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			apiClient, err := f.newKnowledgeClient()
			if err != nil {
				return err
			}
			docs, err := apiClient.ListKnowledge(cmd.Context(), projectID, category, keyword, includeGlobal, limit)
			if err != nil {
				return err
			}
			if f.Flags.JSON {
				return output.WriteJSON(f.IO.Out, docs)
			}
			if len(docs) == 0 {
				_, _ = fmt.Fprintln(f.IO.Out, "No personal knowledge documents found.")
				return nil
			}
			rows := make([][]string, 0, len(docs))
			for _, d := range docs {
				rows = append(rows, []string{d.DocID, d.Category, fmt.Sprintf("v%d", d.Version), d.Title})
			}
			return output.RenderTable(f.IO, []string{"DOC_ID", "CATEGORY", "VERSION", "TITLE"}, rows)
		},
	}
	cmd.Flags().StringVar(&projectID, "project", "", "Filter by personal project ID")
	cmd.Flags().BoolVar(&includeGlobal, "include-global", true, "Include personal global docs when filtering by project")
	cmd.Flags().StringVar(&category, "category", "", "Filter by category (note/guideline/memory/snippet/reference)")
	cmd.Flags().StringVar(&keyword, "keyword", "", "Search keyword")
	cmd.Flags().IntVar(&limit, "limit", 20, "Maximum number of documents to return")
	return cmd
}

func newKnowledgeGetCommand(f *Factory) *cobra.Command {
	return &cobra.Command{
		Use:   "get <doc-id>",
		Short: "Read one personal Agent Knowledge document",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			apiClient, err := f.newKnowledgeClient()
			if err != nil {
				return err
			}
			doc, err := apiClient.GetKnowledge(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if f.Flags.JSON {
				return output.WriteJSON(f.IO.Out, doc)
			}
			_, _ = fmt.Fprintf(f.IO.Out, "# %s [%s v%d]\n\n%s\n", doc.Title, doc.Category, doc.Version, doc.Content)
			return nil
		},
	}
}

func newKnowledgeCreateCommand(f *Factory) *cobra.Command {
	var (
		projectID string
		title     string
		category  string
		tagsCSV   string
		content   string
		filePath  string
	)
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a personal Agent Knowledge document",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			body, err := resolveKnowledgeContent(content, filePath)
			if err != nil {
				return err
			}
			apiClient, err := f.newKnowledgeClient()
			if err != nil {
				return err
			}
			doc, err := apiClient.CreateKnowledge(cmd.Context(), client.CreateKnowledgeRequest{
				ProjectID: strings.TrimSpace(projectID),
				Title:     strings.TrimSpace(title),
				Category:  strings.TrimSpace(category),
				Tags:      splitCSV(tagsCSV),
				Content:   body,
				Source:    "agent",
			})
			if err != nil {
				return err
			}
			if f.Flags.JSON {
				return output.WriteJSON(f.IO.Out, doc)
			}
			_, _ = fmt.Fprintf(f.IO.Out, "Created knowledge doc %s (v%d): %s\n", doc.DocID, doc.Version, doc.Title)
			return nil
		},
	}
	cmd.Flags().StringVar(&projectID, "project", "", "Optional personal project ID (empty for global)")
	cmd.Flags().StringVar(&title, "title", "", "Document title (required)")
	cmd.Flags().StringVar(&category, "category", "note", "Category (note/guideline/memory/snippet/reference)")
	cmd.Flags().StringVar(&tagsCSV, "tags", "", "Comma-separated tags")
	cmd.Flags().StringVar(&content, "content", "", "Markdown content")
	cmd.Flags().StringVar(&filePath, "file", "", "Read Markdown content from local file")
	_ = cmd.MarkFlagRequired("title")
	return cmd
}

func newKnowledgeUpdateCommand(f *Factory) *cobra.Command {
	var (
		title           string
		category        string
		tagsCSV         string
		content         string
		filePath        string
		expectedVersion int32
	)
	cmd := &cobra.Command{
		Use:   "update <doc-id>",
		Short: "Update a personal Agent Knowledge document",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			apiClient, err := f.newKnowledgeClient()
			if err != nil {
				return err
			}
			req := client.UpdateKnowledgeRequest{
				Title:           strings.TrimSpace(title),
				Category:        strings.TrimSpace(category),
				Source:          "agent",
				ExpectedVersion: expectedVersion,
			}
			if cmd.Flags().Changed("tags") {
				req.Tags = splitCSV(tagsCSV)
				req.ReplaceTags = true
			}
			if cmd.Flags().Changed("content") || cmd.Flags().Changed("file") {
				body, readErr := resolveKnowledgeContent(content, filePath)
				if readErr != nil {
					return readErr
				}
				req.Content = &body
			}
			doc, err := apiClient.UpdateKnowledge(cmd.Context(), args[0], req)
			if err != nil {
				return err
			}
			if f.Flags.JSON {
				return output.WriteJSON(f.IO.Out, doc)
			}
			_, _ = fmt.Fprintf(f.IO.Out, "Updated knowledge doc %s (v%d): %s\n", doc.DocID, doc.Version, doc.Title)
			return nil
		},
	}
	cmd.Flags().StringVar(&title, "title", "", "New document title")
	cmd.Flags().StringVar(&category, "category", "", "New category")
	cmd.Flags().StringVar(&tagsCSV, "tags", "", "Replace tags (comma-separated)")
	cmd.Flags().StringVar(&content, "content", "", "New Markdown content")
	cmd.Flags().StringVar(&filePath, "file", "", "Read new Markdown content from local file")
	cmd.Flags().Int32Var(&expectedVersion, "version", 0, "Expected optimistic-lock version")
	return cmd
}

func newKnowledgeDeleteCommand(f *Factory) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <doc-id>",
		Short: "Delete a personal Agent Knowledge document",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			apiClient, err := f.newKnowledgeClient()
			if err != nil {
				return err
			}
			if err := apiClient.DeleteKnowledge(cmd.Context(), args[0]); err != nil {
				return err
			}
			if f.Flags.JSON {
				return output.WriteJSON(f.IO.Out, map[string]any{"deleted": true, "doc_id": args[0]})
			}
			_, _ = fmt.Fprintf(f.IO.Out, "Deleted knowledge doc %s\n", args[0])
			return nil
		},
	}
}

func (f *Factory) newKnowledgeClient() (*client.Client, error) {
	resolved, err := f.ResolveConfig(config.Overrides{})
	if err != nil {
		return nil, err
	}
	return f.NewRunnerClient(resolved)
}

func resolveKnowledgeContent(content, filePath string) (string, error) {
	if strings.TrimSpace(filePath) != "" {
		raw, err := os.ReadFile(strings.TrimSpace(filePath))
		if err != nil {
			return "", exitcode.Wrap(exitcode.General, "read knowledge file", err)
		}
		return string(raw), nil
	}
	return content, nil
}
