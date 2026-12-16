package ui

import (
	lipglossv2 "charm.land/lipgloss/v2"
	"github.com/charmbracelet/lipgloss"
	"github.com/ionut-t/goeditor"
)

// The shell follows the terminal background; cyan is reserved for focus.
var (
	colAccent    = lipgloss.AdaptiveColor{Light: "#0E7490", Dark: "#70D7D0"}
	colDim       = lipgloss.AdaptiveColor{Light: "#64748B", Dark: "#8B98A5"}
	colOk        = colAccent
	colWarn      = lipgloss.AdaptiveColor{Light: "#9A6700", Dark: "#D4AD6A"}
	colErr       = lipgloss.AdaptiveColor{Light: "#BE3144", Dark: "#F08080"}
	colWorking   = colAccent
	colBlock     = colDim
	colText      = lipgloss.AdaptiveColor{Light: "#243447", Dark: "#DCE4EA"}
	colSelection = lipgloss.AdaptiveColor{Light: "#DCEEF0", Dark: "#1E353C"}
	stTitle      = lipgloss.NewStyle().Bold(true).Foreground(colAccent)
	stHeading    = lipgloss.NewStyle().Bold(true).Foreground(colText)
	stDim        = lipgloss.NewStyle().Foreground(colDim)
	stSelected   = lipgloss.NewStyle().Foreground(colText).Background(colSelection).Bold(true)
	stPanel      = lipgloss.NewStyle().Border(lipgloss.NormalBorder()).BorderForeground(colDim)
	stAlert      = lipgloss.NewStyle().Foreground(colErr)
	stOk         = lipgloss.NewStyle().Foreground(colOk)
	stWarn       = lipgloss.NewStyle().Foreground(colWarn)
)

func workbenchEditorTheme() goeditor.Theme {
	dark := lipgloss.HasDarkBackground()
	theme := goeditor.DefaultTheme(dark)
	accent, muted, text, selected, bar, base := "#70D7D0", "#8B98A5", "#DCE4EA", "#1E353C", "#202A33", "#172029"
	if !dark {
		accent, muted, text, selected, bar, base = "#0E7490", "#64748B", "#243447", "#DCEEF0", "#E7EEF2", "#FFFFFF"
	}
	plain := lipglossv2.NewStyle().Foreground(lipglossv2.Color(text))
	dim := lipglossv2.NewStyle().Foreground(lipglossv2.Color(muted))
	mode := lipglossv2.NewStyle().Foreground(lipglossv2.Color(base)).Background(lipglossv2.Color(accent)).Bold(true)
	theme.NormalModeStyle = mode
	theme.InsertModeStyle = mode
	theme.VisualModeStyle = mode
	theme.CommandModeStyle = mode
	theme.SearchModeStyle = mode
	theme.StatusLineStyle = dim.Background(lipglossv2.Color(bar))
	theme.CommandLineStyle = plain
	theme.CurrentLineStyle = lipglossv2.NewStyle()
	theme.LineNumberStyle = dim.Width(4).Align(lipglossv2.Right)
	theme.CurrentLineNumberStyle = theme.LineNumberStyle.Foreground(lipglossv2.Color(accent))
	theme.SelectionStyle = plain.Background(lipglossv2.Color(selected))
	theme.HighlightYankStyle = theme.SelectionStyle
	theme.PlaceholderStyle = dim
	theme.MessageStyle = dim
	theme.SearchHighlightStyle = theme.SelectionStyle
	theme.SearchInputPromptStyle = plain.Foreground(lipglossv2.Color(accent))
	theme.SearchInputTextStyle = plain
	theme.SearchInputCursorStyle = plain.Foreground(lipglossv2.Color(accent))
	if dark {
		theme.ErrorStyle = plain.Foreground(lipglossv2.Color("#F08080"))
	} else {
		theme.ErrorStyle = plain.Foreground(lipglossv2.Color("#BE3144"))
	}
	return theme
}
