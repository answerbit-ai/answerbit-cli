package output

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"unicode"

	"charm.land/lipgloss/v2"
)

// WritePrettyJSON writes formatted JSON to streams.Out. On interactive TTYs with color enabled
// (and when rawJSON is false), it applies calm Crush-aligned syntax highlighting; on pipes,
// --json, or NO_COLOR it emits pure unstyled JSON safe for jq and machine parsing.
func WritePrettyJSON(streams IOStreams, v any, rawJSON bool) error {
	if rawJSON || !ColorEnabled(streams.IsOutTTY) {
		return WriteJSON(streams.Out, v)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	highlighted := highlightJSON(buf.String(), DefaultPalette())
	_, err := io.WriteString(streams.Out, highlighted)
	return err
}

func highlightJSON(src string, p Palette) string {
	keyStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(p.Primary))
	strStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(p.Success))
	numStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(p.Accent))
	boolStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(p.Warning))
	nullStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(p.FgMuted))
	punctStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(p.FgSubtle))

	var b strings.Builder
	b.Grow(len(src) * 2)

	n := len(src)
	for i := 0; i < n; {
		ch := src[i]
		switch ch {
		case '"':
			end := scanJSONStringEnd(src, i)
			token := src[i:end]
			// Look ahead past whitespace to determine whether this string is an object key.
			j := end
			for j < n && (src[j] == ' ' || src[j] == '\t') {
				j++
			}
			if j < n && src[j] == ':' {
				b.WriteString(keyStyle.Render(token))
			} else {
				b.WriteString(strStyle.Render(token))
			}
			i = end
		case '{', '}', '[', ']', ':', ',':
			b.WriteString(punctStyle.Render(string(ch)))
			i++
		case 't':
			if strings.HasPrefix(src[i:], "true") {
				b.WriteString(boolStyle.Render("true"))
				i += 4
				continue
			}
			b.WriteByte(ch)
			i++
		case 'f':
			if strings.HasPrefix(src[i:], "false") {
				b.WriteString(boolStyle.Render("false"))
				i += 5
				continue
			}
			b.WriteByte(ch)
			i++
		case 'n':
			if strings.HasPrefix(src[i:], "null") {
				b.WriteString(nullStyle.Render("null"))
				i += 4
				continue
			}
			b.WriteByte(ch)
			i++
		default:
			if ch == '-' || (ch >= '0' && ch <= '9') {
				end := scanJSONNumberEnd(src, i)
				b.WriteString(numStyle.Render(src[i:end]))
				i = end
				continue
			}
			b.WriteByte(ch)
			i++
		}
	}
	return b.String()
}

func scanJSONStringEnd(s string, start int) int {
	i := start + 1
	for i < len(s) {
		if s[i] == '\\' {
			i += 2
			continue
		}
		if s[i] == '"' {
			return i + 1
		}
		i++
	}
	return len(s)
}

func scanJSONNumberEnd(s string, start int) int {
	i := start
	for i < len(s) {
		c := s[i]
		if (c >= '0' && c <= '9') || c == '-' || c == '+' || c == '.' || c == 'e' || c == 'E' {
			i++
			continue
		}
		break
	}
	return i
}

// TruncateWords trims text to at most maxCols display columns on a clean word boundary when possible.
func TruncateWords(s string, maxCols int) string {
	clean := strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if maxCols <= 3 || lipgloss.Width(clean) <= maxCols {
		return clean
	}
	limit := maxCols - 1 // leave room for ellipsis
	var (
		b            strings.Builder
		width        int
		lastSpaceLen int
	)
	for _, r := range clean {
		rw := lipgloss.Width(string(r))
		if width+rw > limit {
			break
		}
		if unicode.IsSpace(r) {
			lastSpaceLen = b.Len()
		}
		b.WriteRune(r)
		width += rw
	}
	out := b.String()
	// Avoid clipping mid-word on ASCII prose when a space appeared in the second half.
	if lastSpaceLen > len(out)/2 {
		out = strings.TrimSpace(out[:lastSpaceLen])
	}
	return strings.TrimRight(out, ".,;: ") + "…"
}

// FormatCommas formats an integer with thousands separators (e.g. 1692186 -> 1,692,186).
func FormatCommas(n int64) string {
	neg := n < 0
	if neg {
		n = -n
	}
	s := fmt.Sprintf("%d", n)
	if len(s) <= 3 {
		if neg {
			return "-" + s
		}
		return s
	}
	var b strings.Builder
	rem := len(s) % 3
	if rem > 0 {
		b.WriteString(s[:rem])
	}
	for i := rem; i < len(s); i += 3 {
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(s[i : i+3])
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}
