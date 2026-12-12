// Command hao-volumes lists a mounted volume, and compares two such lists: the check that two images made from one kit by
// two assemblers hold the same system. It only reads.
//
//	hao-volumes list DIR > system-go.jsonl
//	hao-volumes compare [-times] [-skip PATH]... [-skip-xattr NAME]... A.jsonl B.jsonl
//
// list writes one JSON object per path below DIR that is on DIR's own volume: type, mode, owner, flags, extended
// attributes, link target, size, sha256, hard links and times. Run it as root on a volume mounted with owners, or what
// only root reads is listed with its error. compare prints the paths that differ, with both values, and exits 1 when
// there is one.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"

	diskimg "github.com/lythka/hao/disk/image"
	"github.com/lythka/hao/plan/assemble"
)

type many []string

func (m *many) String() string     { return fmt.Sprint(*m) }
func (m *many) Set(s string) error { *m = append(*m, s); return nil }

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	usage := func() int {
		fmt.Fprintln(os.Stderr, "usage: hao-volumes list DIR | hao-volumes compare [-times] [-skip PATH]... [-skip-xattr NAME]... A B | hao-volumes pristine -payload DIR -volgroup BIN -out IMG -work DIR [-name NAME] [-size BYTES]")
		return 2
	}
	if len(args) < 1 {
		return usage()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	switch args[0] {
	case "list":
		if len(args) != 2 {
			return usage()
		}
		if err := diskimg.ListVolume(ctx, args[1], os.Stdout, nil); err != nil {
			fmt.Fprintln(os.Stderr, "hao-volumes:", err)
			return 1
		}
		return 0
	case "compare":
		var c diskimg.Compare
		var skip, xattrs many
		flags := flag.NewFlagSet("compare", flag.ContinueOnError)
		flags.BoolVar(&c.Times, "times", false, "compare modification and creation times too")
		flags.Var(&skip, "skip", "leave out this path and what is below it (repeat)")
		flags.Var(&xattrs, "skip-xattr", "leave out this extended attribute (repeat)")
		if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 2 {
			return usage()
		}
		c.Skip, c.SkipXattrs = skip, xattrs
		var lists [2][]diskimg.Entry
		for i, name := range flags.Args() {
			f, err := os.Open(name)
			if err == nil {
				lists[i], err = diskimg.ReadList(f)
				f.Close()
			}
			if err != nil {
				fmt.Fprintln(os.Stderr, "hao-volumes:", name+":", err)
				return 1
			}
		}
		differences := c.Differences(lists[0], lists[1])
		for _, d := range differences {
			fmt.Println(d)
		}
		fmt.Fprintf(os.Stderr, "%d paths in A, %d in B, %d differ\n", len(lists[0]), len(lists[1]), len(differences))
		if len(differences) > 0 {
			return 1
		}
		return 0
	case "pristine":
		var cfg assemble.PristineConfig
		flags := flag.NewFlagSet("pristine", flag.ContinueOnError)
		flags.StringVar(&cfg.Payload, "payload", "", "folder holding macOS 27 filesystem.dmg")
		flags.StringVar(&cfg.VolGroup, "volgroup", "", "path to volgroup helper")
		flags.StringVar(&cfg.Image, "out", "", "destination raw .img path")
		flags.StringVar(&cfg.Work, "work", "", "new work directory for mount points and logs")
		flags.StringVar(&cfg.Name, "name", "macOS", "APFS System volume name")
		flags.Int64Var(&cfg.Size, "size", 80<<30, "raw image size in bytes")
		if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 {
			return usage()
		}
		cfg.Say = func(s string) { fmt.Fprintln(os.Stderr, s) }
		if err := assemble.AssemblePristine(ctx, cfg); err != nil {
			fmt.Fprintln(os.Stderr, "hao-volumes pristine:", err)
			return 1
		}
		fmt.Fprintln(os.Stderr, "pristine image complete:", cfg.Image)
		return 0
	}
	return usage()
}
