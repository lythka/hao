package engine

import (
	"fmt"
	"strings"
)

// About is release R in a person's words, as Markdown, from what the release says about itself.
func About(r *Release, d Data) string {
	var b strings.Builder
	list := func(title string, items []string) {
		if len(items) == 0 {
			return
		}
		fmt.Fprintf(&b, "## %s\n\n", title)
		for _, x := range items {
			fmt.Fprintf(&b, "- %s\n", x)
		}
		b.WriteString("\n")
	}
	var proven []string
	for _, m := range r.ProvenModels {
		proven = append(proven, d.ModelName(m)+" (`"+m+"`)")
	}
	list("Proven on", proven)
	list("Notes", r.Notes)
	if st := strings.Join(strings.Fields(d.Statement), " "); st != "" {
		b.WriteString("## Security\n\n" + st + "\n\n")
	}
	var not []string
	for _, u := range r.Unvalidated {
		not = append(not, fmt.Sprint(u))
	}
	list("Not yet proven on hardware", not)
	b.WriteString("## Check it yourself\n\nThe release pins every download by its sha256. *Verify the release* in the command list checks them, and the release's signature.\n")
	return b.String()
}

// Contents is what the release is made of, by the four sources' names.
func Contents(r *Release, d Data) []Row {
	short := func(c string) string { return c[:min(9, len(c))] }
	return []Row{{"Golden Gate", d.MacOSName(r.GoldenBuild)}, {"Tahoe", "macOS 26 (" + r.DonorBuild + ")"}, {"OCLP", short(r.OCLP)},
		{"hao", short(r.HaoPatcher)}, {"hao-runtime", short(r.HaoRuntime)}, {"Fixes", fmt.Sprint(len(r.Recipes))},
		{"Downloads", fmt.Sprintf("%d files, pinned by sha256", len(r.Downloads))}}
}
