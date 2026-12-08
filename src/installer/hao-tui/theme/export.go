package theme

import "encoding/json"

// Export is every theme with its derived roles, as JSON: the gallery, the contrast checker and the Python CLI read it.
func Export() ([]byte, error) {
	type out struct {
		ID, Name, Blurb, Kind, Credit string
		Tokens                        any
		Origins                       [4]string
		Glow                          []string
		Track, Tint                   string
	}
	var list []out
	for _, t := range All() {
		list = append(list, out{t.ID, t.Name, t.Blurb, string(t.Kind), t.Credit, t.Tokens, t.Origins, t.Glow, t.Track, t.Tint})
	}
	return json.MarshalIndent(list, "", "  ")
}
