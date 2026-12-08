package engine

import (
	"context"
	"testing"
)

// The demo plays the recorded verify-release: every check, then hao's own run.end.
func TestDemoStreamEndsWithRunEnd(t *testing.T) {
	SetDemoPace(0)
	var evs []Ev
	for e := range (Hao{Demo: true}).Stream(context.Background(), "verify-release") {
		evs = append(evs, e)
	}
	if len(evs) < 50 || evs[len(evs)-1].Name() != "run.end" || evs[len(evs)-1].State() != OK {
		t.Fatalf("%d events, last %v", len(evs), evs[len(evs)-1])
	}
	states := map[State]int{}
	for _, e := range evs {
		states[e.State()]++
	}
	if states[OK] < 48 || states[Skip] != 5 {
		t.Fatalf("states %v", states)
	}
}

// A command hao does not have in the recordings still ends.
func TestDemoUnknownCommandEnds(t *testing.T) {
	SetDemoPace(0)
	n := 0
	for e := range (Hao{Demo: true}).Stream(context.Background(), "nothing") {
		n++
		if e.Name() != "run.end" {
			t.Fatal(e)
		}
	}
	if n != 1 {
		t.Fatal(n)
	}
}

// The demo Mac has one Thunderbolt Ethernet port with a gigabit cable live; Wi-Fi is not a wired port.
func TestEthernetOnTheDemoMac(t *testing.T) {
	links := Ethernet(context.Background(), DemoMac())
	if len(links) != 1 || links[0].Device != "en7" || !links[0].Active || links[0].Media != "1000baseT" {
		t.Fatalf("%+v", links)
	}
}

// What a release downloads leaves out the files read in place (Apple's restore image, the Tahoe installer).
func TestOriginBytesLeaveOutStreamedFiles(t *testing.T) {
	r := &Release{Downloads: []Download{
		{Row: "ipsw_27_0", Size: 25 * GB, Stream: true}, {Row: "installer", Size: 18 * GB, Stream: true},
		{Row: "kdk", Size: GB}, {Row: "psp_2.0.5", Size: GB / 2},
	}}
	b := OriginBytes(r)
	if b[OriginGoldenGate] != 0 || b[OriginTahoe] != GB || b[OriginOCLP] != GB/2 || len(Streamed(r)) != 2 {
		t.Fatalf("%v, streamed %d", b, len(Streamed(r)))
	}
}
