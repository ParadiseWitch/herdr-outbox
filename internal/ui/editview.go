package ui

import (
	"strings"

	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// The textarea has no selection model at all, and the terminal's own drag-select
// cannot survive here: the list redraws on every tick, which wipes a native
// selection about a second after it is made. So selection lives in the editor and
// is drawn by it.
//
// Positions are display coordinates — a soft-wrapped row and a column in it —
// rather than offsets into the body. Wrapping drops a trailing space at a break,
// so an offset in the text and a cell on screen are not the same count, and
// mapping between them is where a selection highlight goes wrong. Working in the
// same coordinates the rows are drawn in removes that whole class of bug.

// editPos is one cell of the rendered body.
type editPos struct {
	row int
	col int
}

func (p editPos) before(q editPos) bool {
	return p.row < q.row || (p.row == q.row && p.col < q.col)
}

// editSelection is a span between two cells. anchor stays where the selection
// started and head follows the cursor, so extending backwards past the anchor
// works the way it does in any editor.
type editSelection struct {
	anchor editPos
	head   editPos
	// marked records that the span was started with the mark rather than a
	// shifted move, so plain cursor moves keep extending it.
	marked bool
}

func (s editSelection) bounds() (lo, hi editPos) {
	if s.head.before(s.anchor) {
		return s.head, s.anchor
	}
	return s.anchor, s.head
}

// editRow is one soft-wrapped line of the body.
type editRow struct {
	runes []rune
	line  int // logical line in the value
	off   int // which wrapped row of that logical line
}

// editGrid lays the body out exactly as the textarea does: word wrap first, then
// hard wrap for anything still too long. Using the same two calls with the same
// width is what keeps the selection view from re-flowing the text under the user
// the moment they start selecting.
func editGrid(value string, width int) []editRow {
	if width < 1 {
		width = 1
	}
	var rows []editRow
	for l, line := range strings.Split(value, "\n") {
		wrapped := ansi.Hardwrap(ansi.Wordwrap(line, width, ""), width, true)
		for off, row := range strings.Split(wrapped, "\n") {
			rows = append(rows, editRow{runes: []rune(row), line: l, off: off})
		}
	}
	if len(rows) == 0 {
		rows = []editRow{{runes: nil}}
	}
	return rows
}

// editCursorPos locates the textarea's cursor in the grid. LineInfo already speaks
// in wrapped rows and columns, so this is a lookup rather than a recomputation.
func editCursorPos(ta textarea.Model, grid []editRow) editPos {
	line, info := ta.Line(), ta.LineInfo()
	for i, r := range grid {
		if r.line == line && r.off == info.RowOffset {
			col := info.ColumnOffset
			if col > len(r.runes) {
				col = len(r.runes)
			}
			return editPos{row: i, col: col}
		}
	}
	return editPos{row: len(grid) - 1}
}

// editWindow scrolls the least it can to keep the cursor on screen, which is the
// rule the textarea follows too. Tracking it on every render — not only while
// selecting — is what stops the view jumping when a selection begins.
func editWindow(prev, height int, cursor editPos, rows int) int {
	if height < 1 {
		height = 1
	}
	start := prev
	if cursor.row < start {
		start = cursor.row
	}
	if cursor.row >= start+height {
		start = cursor.row - height + 1
	}
	if max := rows - height; start > max {
		start = max
	}
	if start < 0 {
		start = 0
	}
	return start
}

var stEditSel = lipgloss.NewStyle().Reverse(true)

// renderEditBody draws the visible rows with the selection reversed out. The
// prompt and the padding to full width match the textarea's own rows, so the
// panel does not change shape when selection starts.
func renderEditBody(grid []editRow, sel editSelection, cursor editPos, start, height, width int, prompt string) string {
	lo, hi := sel.bounds()
	var b strings.Builder
	for i := 0; i < height; i++ {
		idx := start + i
		b.WriteString(stDim.Render(prompt))
		if idx >= len(grid) {
			// Past the end of the body the textarea draws its end-of-buffer mark;
			// an empty row here would leave a ragged edge down the panel.
			b.WriteString(stDim.Render("~"))
			b.WriteString(strings.Repeat(" ", max(0, width-1)))
			b.WriteRune('\n')
			continue
		}
		runes := grid[idx].runes
		text := string(runes)
		if ansi.StringWidth(text) > width {
			// The overflow is always a trailing space the wrapper kept; drawing it
			// would push the row one cell past the panel.
			runes = []rune(strings.TrimSuffix(text, " "))
		}
		from, to := 0, 0
		if idx > lo.row && idx < hi.row {
			from, to = 0, len(runes)
		} else if idx == lo.row && idx == hi.row {
			from, to = clampCol(lo.col, len(runes)), clampCol(hi.col, len(runes))
		} else if idx == lo.row {
			from, to = clampCol(lo.col, len(runes)), len(runes)
		} else if idx == hi.row {
			from, to = 0, clampCol(hi.col, len(runes))
		}
		if idx == cursor.row {
			// The cursor stays visible inside a selection: without it the user
			// cannot see which end of the span they are moving.
			c := clampCol(cursor.col, len(runes))
			b.WriteString(renderEditSpan(runes, from, to, c))
		} else {
			b.WriteString(renderEditSpan(runes, from, to, -1))
		}
		pad := width - ansi.StringWidth(string(runes))
		if pad > 0 {
			b.WriteString(strings.Repeat(" ", pad))
		}
		b.WriteRune('\n')
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func clampCol(col, n int) int {
	if col < 0 {
		return 0
	}
	if col > n {
		return n
	}
	return col
}

// renderEditSpan writes one row in three parts — before, selected, after — with
// the cursor cell reversed on its own so it stays visible either way.
func renderEditSpan(runes []rune, from, to, cursor int) string {
	var b strings.Builder
	for i, r := range runes {
		cell := string(r)
		switch {
		case i == cursor:
			b.WriteString(stEditSel.Render(cell))
		case i >= from && i < to:
			b.WriteString(stEditSel.Render(cell))
		default:
			b.WriteString(cell)
		}
	}
	if cursor == len(runes) {
		b.WriteString(stEditSel.Render(" "))
	}
	return b.String()
}

// selectedText is what a copy puts on the clipboard: the rows of the span, joined
// with newlines. A soft-wrapped paragraph therefore copies as the lines it is
// drawn as, which is what dragging over it in a terminal would give too.
func selectedText(grid []editRow, sel editSelection) string {
	lo, hi := sel.bounds()
	var lines []string
	for i := lo.row; i <= hi.row && i < len(grid); i++ {
		runes := grid[i].runes
		from, to := 0, len(runes)
		if i == lo.row {
			from = clampCol(lo.col, len(runes))
		}
		if i == hi.row {
			to = clampCol(hi.col, len(runes))
		}
		if from > to {
			from = to
		}
		lines = append(lines, string(runes[from:to]))
	}
	return strings.Join(lines, "\n")
}
