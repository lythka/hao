package app

import "strings"

// Ground gives every cell of a w×h block without a background the ground colour (style.Styles.Ground).
func Ground(c *Ctx, s string, w, h int, bg string) string { return c.S.Ground(s, w, h, bg) }

// GroundLines is Ground split into rows.
func GroundLines(c *Ctx, s string, w, h int, bg string) []string {
	return strings.Split(Ground(c, s, w, h, bg), "\n")
}
