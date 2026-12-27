package output

import (
	"os"
	"strings"

	"charm.land/glamour/v2"
	"charm.land/glamour/v2/ansi"
)

const (
	minMarkdownWidth = 60
	maxMarkdownWidth = 104
)

// RenderMarkdown renders Markdown (headings, tables, lists, code) with Glamour using Answerbit's
// unified semantic stylesheet. Falls back cleanly to the raw Markdown if rendering fails.
func RenderMarkdown(md string, termWidth int) string {
	if strings.TrimSpace(md) == "" {
		return md
	}
	wrap := termWidth - 2
	if wrap < minMarkdownWidth {
		wrap = minMarkdownWidth
	}
	if wrap > maxMarkdownWidth {
		wrap = maxMarkdownWidth
	}

	opts := []glamour.TermRendererOption{
		glamour.WithWordWrap(wrap),
		glamour.WithTableWrap(true),
	}
	if os.Getenv("GLAMOUR_STYLE") != "" {
		opts = append(opts, glamour.WithEnvironmentConfig())
	} else {
		opts = append(opts, glamour.WithStyles(buildMarkdownStyle(DefaultPalette())))
	}

	renderer, err := glamour.NewTermRenderer(opts...)
	if err != nil {
		return md
	}
	rendered, err := renderer.Render(md)
	if err != nil {
		return md
	}
	return strings.TrimLeft(rendered, "\n")
}

// buildMarkdownStyle creates a calm, margin-free Glamour stylesheet aligned with Answerbit's
// terminal palette and Charm Crush's typographic conventions.
func buildMarkdownStyle(p Palette) ansi.StyleConfig {
	zero := uint(0)
	one := uint(1)
	trueVal := true
	falseVal := false

	codeTheme := "dracula"
	if p.IsLight {
		codeTheme = "github"
	}

	return ansi.StyleConfig{
		Document: ansi.StyleBlock{
			Margin: &zero,
		},
		BlockQuote: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				Color: strPtr(p.FgSubtle),
			},
			Indent:      &one,
			IndentToken: strPtr(IconBorder + " "),
		},
		List: ansi.StyleList{
			LevelIndent: 2,
		},
		Heading: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				BlockSuffix: "\n",
				Color:       strPtr(p.Primary),
				Bold:        &trueVal,
			},
		},
		H1: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				Color: strPtr(p.Primary),
				Bold:  &trueVal,
			},
		},
		H2: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				Color: strPtr(p.Accent),
				Bold:  &trueVal,
			},
		},
		H3: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				Color: strPtr(p.Accent),
				Bold:  &trueVal,
			},
		},
		H4: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				Color: strPtr(p.FgSubtle),
				Bold:  &trueVal,
			},
		},
		H5: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				Color: strPtr(p.FgSubtle),
				Bold:  &trueVal,
			},
		},
		H6: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				Color: strPtr(p.FgMuted),
				Bold:  &falseVal,
			},
		},
		Strikethrough: ansi.StylePrimitive{
			CrossedOut: &trueVal,
		},
		Emph: ansi.StylePrimitive{
			Italic: &trueVal,
		},
		Strong: ansi.StylePrimitive{
			Bold: &trueVal,
		},
		HorizontalRule: ansi.StylePrimitive{
			Color:  strPtr(p.Separator),
			Format: "\n" + strings.Repeat(IconSeparator, 24) + "\n",
		},
		Item: ansi.StylePrimitive{
			BlockPrefix: IconBullet + " ",
		},
		Enumeration: ansi.StylePrimitive{
			BlockPrefix: ". ",
		},
		Task: ansi.StyleTask{
			Ticked:   "[" + IconSuccess + "] ",
			Unticked: "[ ] ",
		},
		Link: ansi.StylePrimitive{
			Color:     strPtr(p.FgSubtle),
			Underline: &trueVal,
		},
		LinkText: ansi.StylePrimitive{
			Color: strPtr(p.Primary),
			Bold:  &trueVal,
		},
		Image: ansi.StylePrimitive{
			Color:     strPtr(p.Accent),
			Underline: &trueVal,
		},
		ImageText: ansi.StylePrimitive{
			Color:  strPtr(p.FgSubtle),
			Format: "Image: {{.text}} " + IconArrow,
		},
		Code: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				Prefix:          " ",
				Suffix:          " ",
				Color:           strPtr(p.Accent),
				BackgroundColor: strPtr(p.CodeBg),
			},
		},
		CodeBlock: ansi.StyleCodeBlock{
			StyleBlock: ansi.StyleBlock{
				Margin: &one,
			},
			Theme: codeTheme,
		},
		Table: ansi.StyleTable{
			StyleBlock: ansi.StyleBlock{
				StylePrimitive: ansi.StylePrimitive{
					Color: strPtr(p.FgSubtle),
				},
			},
			CenterSeparator: strPtr(IconSeparator),
			ColumnSeparator: strPtr(" "),
			RowSeparator:    strPtr(IconSeparator),
		},
		DefinitionDescription: ansi.StylePrimitive{
			BlockPrefix: "\n",
		},
		Paragraph: ansi.StyleBlock{
			Margin: &zero,
		},
		HTMLBlock: ansi.StyleBlock{
			Margin: &zero,
		},
		Text: ansi.StylePrimitive{},
	}
}

func strPtr(s string) *string {
	return &s
}
