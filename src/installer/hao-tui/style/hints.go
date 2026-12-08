package style

// Hint is one key-hint entry. Weight orders dropping under width pressure: the help component drops from the
// right, so the app sorts by weight first. Give global hints (theme, quit) higher weights than the screen's own.
type Hint struct {
	Keys   string
	Action string
	Weight int
}
