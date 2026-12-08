package ui

import "github.com/lythka/hao-patcher/src/installer/hao-tui/style"

// hao's palette. hao is dark only; there is no light theme. It keeps the Python CLI's vocabulary
// (tools/hao/src/console.py): hao teal for focus, actions and progress; green for done; amber only for erasing; red for a stop; blue for information. The four origins
// (Apple, Tahoe, OCLP, hao) are the chart series. Every pair below passes tui-theme's contrast.py --family-bound:
// text 4.50:1, meaningful marks 3.00:1, disabled 3.00:1 on its own fill.

// Dark is a near-black canvas with a cool cast.
var Dark = style.Tokens{
	BG: "#121619", Surface: "#1A1F23", Overlay: "#222930",
	Text: "#E6E9EB", Muted: "#9AA1AA", Emphasis: "#FFFFFF",
	Primary: "#5FD6B4", Secondary: "#B8C4CC",
	Accent: "#5FD6B4", OnAccent: "#0B1F1A",
	Selection: "#1F3D36", OnSelection: "#F2FFFB",
	Focus: "#5FD6B4", BorderFocused: "#5FD6B4",
	Border: "#343C44", BorderStrong: "#6E7883",
	Disabled: "#8A929B", DisabledBG: "#262D34",
	Success: "#62D394", Warning: "#F1C453", Error: "#FF7A7A", Info: "#6DB7FF",
	OverlayMuted: "#9AA1AA", OverlaySuccess: "#62D394", OverlayWarning: "#F1C453", OverlayError: "#FF7A7A", OverlayInfo: "#6DB7FF",
}

// Origins are the colours of the four places macOS parts come from, in the order Apple, Tahoe, OCLP, hao.
var Origins = [4]string{"#C3C8D0", "#F0A54E", "#C79DFF", "#5FD6B4"}
