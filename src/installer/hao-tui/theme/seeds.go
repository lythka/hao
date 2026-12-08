package theme

import "charm.land/tone"

// The themes, in picker order. Origins are always Golden Gate, Tahoe, OCLP, hao: the four places a part of macOS 27 on an
// Intel Mac comes from. Each is a colour the theme already has: Golden Gate its orange or brown and Tahoe its blue (the
// colours of those two systems), OCLP and hao as they were. Phosphor and Amber CRT have one hue and no blue: Tahoe there
// is their pale text colour. Gruvbox's Golden Gate is its neutral orange, because its bright orange is the warning.
// Status colours keep one meaning in every theme: success is done, warning is only where something is erased, error is
// a stop, info is information.
var seeds = []Seed{
	{
		ID: "hao", Name: "hao", Kind: Brand,
		Blurb: "hao's own: a cool near-black, one cyan for what you can act on",
		BG:    "#101417", Surface: "#1A1F24", Overlay: "#232A31", Muted: "#B4BBC3", Border: "#343C44",
		Text: "#F3F5F6", Accent: "#4CCFD6",
		Success: "#62D394", Warning: "#F1C453", Error: "#FF7A7A", Info: "#6DB7FF",
		Origins: [4]string{"#F0A54E", "#6DB7FF", "#C79DFF", "#4CCFD6"},
		Glow:    []string{"#4CCFD6", "#6DB7FF", "#A58BFF"},
	},
	{
		ID: "lagoon", Name: "Lagoon", Kind: Original,
		Blurb: "the first hao palette: the same canvas with a softer teal",
		BG:    "#101417", Surface: "#1A1F24", Overlay: "#232A31", Muted: "#B4BBC3", Border: "#343C44",
		Text: "#F3F5F6", Accent: "#5FD6B4",
		Success: "#62D394", Warning: "#F1C453", Error: "#FF7A7A", Info: "#6DB7FF",
		Origins: [4]string{"#F0A54E", "#6DB7FF", "#C79DFF", "#5FD6B4"},
		Glow:    []string{"#5FD6B4", "#4CCFD6", "#6DB7FF"},
	},
	{
		ID: "golden-gate", Name: "Golden Gate", Kind: Original,
		Blurb: "fog over the bay at dusk, and the bridge's International Orange",
		BG:    "#10141C", Text: "#E4E8EF", Accent: "#FF7043",
		Success: "#6CD49A", Warning: "#F4C95D", Error: "#FF6B81", Info: "#7AB6FF",
		Origins: [4]string{"#E9A55A", "#7AB6FF", "#B79CFF", "#FF7043"},
		Glow:    []string{"#FF7043", "#FF9A5C", "#F4C95D"},
	},
	{
		ID: "tahoe", Name: "Tahoe", Kind: Original,
		Blurb: "deep lake water under granite and snow",
		BG:    "#0D161C", Text: "#E2ECF0", Accent: "#62B6F7",
		Success: "#6BD39B", Warning: "#EFC55E", Error: "#FF7B7B", Info: "#8FD0FF",
		Origins: [4]string{"#F0A54E", "#8FD0FF", "#BF9BFF", "#62B6F7"},
		Glow:    []string{"#9FE3FF", "#62B6F7", "#3E7BFA"},
	},
	{
		ID: "ivy-bridge", Name: "Ivy Bridge", Kind: Original,
		Blurb: "for the Mac it was proven on: ivy green on graphite",
		BG:    "#121512", Text: "#E5EAE3", Accent: "#9BD45A",
		Success: "#5FD39A", Warning: "#F0C85A", Error: "#FF7A70", Info: "#73B4FF",
		Origins: [4]string{"#EFA557", "#73B4FF", "#C29CFF", "#9BD45A"},
		Glow:    []string{"#D6F08A", "#9BD45A", "#4CC08A"},
	},
	{
		ID: "aurora", Name: "Aurora", Kind: Original,
		Blurb: "a polar night with green and violet light",
		BG:    "#100F1A", Text: "#E7E5F2", Accent: "#B18CFF",
		Success: "#5EE0A8", Warning: "#F2CB62", Error: "#FF7398", Info: "#76B9FF",
		Origins: [4]string{"#F0A65A", "#76B9FF", "#FF8FD8", "#B18CFF"},
		Glow:    []string{"#5EE0A8", "#76B9FF", "#B18CFF"},
	},
	{
		ID: "ember", Name: "Ember", Kind: Original,
		Blurb: "a fire burned down to coals: warm, low and easy at night",
		BG:    "#16110E", Text: "#EFE6DF", Accent: "#FF8F5E",
		Success: "#7BD08F", Warning: "#F5C65E", Error: "#FF6F6F", Info: "#86B8F5",
		Origins: [4]string{"#E8B15A", "#86B8F5", "#C9A2FF", "#FF8F5E"},
		Glow:    []string{"#FFC46B", "#FF8F5E", "#FF5F6D"},
	},
	{
		ID: "phosphor", Name: "Phosphor", Kind: Original,
		Blurb: "a green-screen terminal, one hue at several strengths",
		BG:    "#07100A", Text: "#B8F5C8", Accent: "#4DFF88", Muted: "#6FBF86",
		Success: "#4DFF88", Warning: "#E5F55C", Error: "#FF6E6E", Info: "#7DE8C8",
		Origins: [4]string{"#E5F55C", "#B8F5C8", "#7DE8C8", "#4DFF88"},
		Glow:    []string{"#B8FFCF", "#4DFF88", "#1FC75A"},
	},
	{
		ID: "amber-crt", Name: "Amber CRT", Kind: Original,
		Blurb: "an amber monitor from 1983, warm and steady",
		BG:    "#120C05", Text: "#FFD9A0", Accent: "#FFB340", Muted: "#C79A5E",
		Success: "#C8E06A", Warning: "#FFE27A", Error: "#FF6E5A", Info: "#F5C98A",
		Origins: [4]string{"#FF9A40", "#FFD9A0", "#E8B4FF", "#FFB340"},
		Glow:    []string{"#FFE7B8", "#FFB340", "#FF7A1F"},
	},
	{
		ID: "high-contrast", Name: "High contrast", Kind: Original,
		Blurb: "black canvas, white text, the strongest separations",
		BG:    "#000000", Surface: "#0E0E0E", Overlay: "#161616", Border: "#5A5A5A", Muted: "#C8C8C8",
		Text: "#FFFFFF", Accent: "#FFE14D",
		Success: "#4DFF91", Warning: "#FFB13B", Error: "#FF5C5C", Info: "#5CC8FF",
		Origins: [4]string{"#FFA04D", "#5CC8FF", "#D9A8FF", "#FFE14D"},
		Glow:    []string{"#FFFFFF", "#FFE14D"},
	},
	charmtone(),
	{
		ID: "catppuccin-mocha", Name: "Catppuccin Mocha", Kind: Community,
		Blurb:  "soothing pastels on a deep mocha base",
		Credit: "Catppuccin, catppuccin/catppuccin (MIT)",
		BG:     "#1E1E2E", Surface: "#28283A", Muted: "#A6ADC8", Border: "#45475A",
		Text: "#CDD6F4", Accent: "#CBA6F7", Secondary: "#F5C2E7",
		Success: "#A6E3A1", Warning: "#F9E2AF", Error: "#F38BA8", Info: "#89B4FA",
		Origins: [4]string{"#FAB387", "#89B4FA", "#F5C2E7", "#CBA6F7"},
		Glow:    []string{"#F5C2E7", "#CBA6F7", "#89B4FA"},
	},
	{
		ID: "tokyo-night", Name: "Tokyo Night", Kind: Community,
		Blurb:  "the lights of downtown Tokyo at night",
		Credit: "Tokyo Night, enkia/tokyo-night-vscode-theme (MIT)",
		BG:     "#1A1B26", Surface: "#1F2335", Overlay: "#292E42", Border: "#3B4261",
		Text: "#C0CAF5", Accent: "#7AA2F7", Secondary: "#BB9AF7",
		Success: "#9ECE6A", Warning: "#E0AF68", Error: "#F7768E", Info: "#7DCFFF",
		Origins: [4]string{"#FF9E64", "#7DCFFF", "#BB9AF7", "#7AA2F7"},
		Glow:    []string{"#7DCFFF", "#7AA2F7", "#BB9AF7"},
	},
	{
		ID: "gruvbox", Name: "Gruvbox", Kind: Community,
		Blurb:  "retro groove: warm earth tones, high legibility",
		Credit: "gruvbox, morhetz/gruvbox (MIT)",
		BG:     "#282828", Surface: "#32302F", Overlay: "#3C3836", Border: "#504945", Muted: "#BDAE93",
		Text: "#EBDBB2", Accent: "#FABD2F", Secondary: "#83A598",
		Success: "#B8BB26", Warning: "#FE8019", Error: "#FB4934", Info: "#83A598",
		Origins: [4]string{"#D65D0E", "#83A598", "#D3869B", "#FABD2F"},
		Glow:    []string{"#FB4934", "#FE8019", "#FABD2F"},
	},
	{
		ID: "nord", Name: "Nord", Kind: Community,
		Blurb:  "an arctic, north-bluish clean palette",
		Credit: "Nord, nordtheme/nord (MIT)",
		BG:     "#2E3440", Surface: "#353C4A", Border: "#4C566A",
		Text: "#ECEFF4", Accent: "#88C0D0", Secondary: "#81A1C1",
		Success: "#A3BE8C", Warning: "#EBCB8B", Error: "#BF616A", Info: "#81A1C1",
		Origins: [4]string{"#D08770", "#81A1C1", "#B48EAD", "#88C0D0"},
		Glow:    []string{"#8FBCBB", "#88C0D0", "#81A1C1"},
	},
	{
		ID: "dracula", Name: "Dracula", Kind: Community,
		Blurb:  "the dark theme for everything",
		Credit: "Dracula, dracula/dracula-theme (MIT)",
		BG:     "#282A36", Surface: "#303241", Border: "#44475A",
		Text: "#F8F8F2", Accent: "#BD93F9", Secondary: "#FF79C6",
		Success: "#50FA7B", Warning: "#F1FA8C", Error: "#FF5555", Info: "#8BE9FD",
		Origins: [4]string{"#FFB86C", "#8BE9FD", "#FF79C6", "#BD93F9"},
		Glow:    []string{"#FF79C6", "#BD93F9", "#8BE9FD"},
	},
	{
		ID: "rose-pine", Name: "Rosé Pine", Kind: Community,
		Blurb:  "all natural pine, faux fur and a bit of soho vibes",
		Credit: "Rosé Pine, rose-pine/rose-pine-theme (MIT)",
		BG:     "#191724", Surface: "#1F1D2E", Overlay: "#26233A", Muted: "#908CAA",
		Text: "#E0DEF4", Accent: "#EBBCBA", Secondary: "#C4A7E7",
		Success: "#9CCFD8", Warning: "#F6C177", Error: "#EB6F92", Info: "#C4A7E7",
		Origins: [4]string{"#F6C177", "#31748F", "#C4A7E7", "#EBBCBA"},
		Glow:    []string{"#EB6F92", "#EBBCBA", "#F6C177"},
	},
	{
		ID: "kanagawa", Name: "Kanagawa", Kind: Community,
		Blurb:  "after Hokusai's Great Wave: ink, foam and faded colour",
		Credit: "Kanagawa, rebelot/kanagawa.nvim (MIT)",
		BG:     "#1F1F28", Surface: "#2A2A37", Overlay: "#363646", Border: "#54546D",
		Text: "#DCD7BA", Accent: "#7E9CD8", Secondary: "#957FB8",
		Success: "#98BB6C", Warning: "#E6C384", Error: "#FF5D62", Info: "#7FB4CA",
		Origins: [4]string{"#FFA066", "#7FB4CA", "#957FB8", "#7E9CD8"},
		Glow:    []string{"#7FB4CA", "#7E9CD8", "#957FB8"},
	},
}

// charmtone is Charm's palette, read from Charm's own tone module so the values follow upstream.
func charmtone() Seed {
	h := func(k tone.Key) string { return k.Hex() }
	return Seed{
		ID: "charmtone", Name: "Charmtone", Kind: Community,
		Blurb:  "Charm's own palette: Hazy, Dolly and Guac on Pepper",
		Credit: "CharmTone, charm.land/tone (MIT)",
		BG:     h(tone.Pepper), Surface: h(tone.BBQ), Muted: h(tone.Smoke),
		Text: h(tone.Salt), Accent: h(tone.Hazy), Secondary: h(tone.Dolly),
		Success: h(tone.Guac), Warning: h(tone.Mustard), Error: h(tone.Coral), Info: h(tone.Sardine),
		Origins: [4]string{h(tone.Tang), h(tone.Sardine), h(tone.Dolly), h(tone.Hazy)},
		Glow:    []string{h(tone.Charple), h(tone.Dolly), h(tone.Julep)},
	}
}
