package engine

import (
	"context"
	"regexp"
	"strings"
)

// Link is one wired port: its name as System Settings says it, the device, and whether a cable is live on it.
type Link struct {
	Port, Device, Media string
	Active              bool
}

var mediaRE = regexp.MustCompile(`media: .*?\(([^ )]+)`)

// Ethernet lists this Mac's wired ports (networksetup), each with its link state and speed (ifconfig). NetBoot
// needs one with a cable to the MacBook Pro.
func Ethernet(ctx context.Context, h Host) []Link {
	out, err := h.Run(ctx, "networksetup", "-listallhardwareports")
	if err != nil {
		return nil
	}
	var links []Link
	var port string
	for _, l := range strings.Split(string(out), "\n") {
		switch {
		case strings.HasPrefix(l, "Hardware Port: "):
			port = strings.TrimPrefix(l, "Hardware Port: ")
		case strings.HasPrefix(l, "Device: "):
			dev := strings.TrimPrefix(l, "Device: ")
			low := strings.ToLower(port)
			if !strings.Contains(low, "ethernet") && !strings.Contains(low, "lan") || strings.Contains(low, "bridge") {
				continue
			}
			k := Link{Port: port, Device: dev}
			if st, err := h.Run(ctx, "ifconfig", dev); err == nil {
				k.Active = strings.Contains(string(st), "status: active")
				if m := mediaRE.FindStringSubmatch(string(st)); m != nil {
					k.Media = m[1]
				}
			}
			links = append(links, k)
		}
	}
	return links
}
