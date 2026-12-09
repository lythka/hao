package make_test

import (
	"bytes"
	"context"
	"fmt"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
	mk "github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch/make"
)

// A patch from two files, into a pack, and applied: the whole way, as the release tools and the recipe step go it.
func Example() {
	ctx := context.Background()
	apple := bytes.Repeat([]byte("a line of the file as its maker shipped it\n"), 200)
	wanted := bytes.Replace(apple, []byte("shipped"), []byte("SHIPPED"), 3)

	// When hao is made: find the pieces, say why, add the patch (Add applies it with the real Apply) and write the pack.
	pieces, _ := mk.Diff(ctx, [][]byte{apple}, wanted, mk.DiffOptions{})
	b, _ := mk.NewBuilder(patch.ScopeRelease)
	entry, err := b.Add(ctx, mk.Patch{
		Recipe: "example-recipe", Path: "usr/share/example.txt", Kind: patch.KindSplice,
		Sources: []mk.File{mk.Bytes(patch.InputName, apple)}, Target: mk.Bytes("output", wanted),
		Mode: "0644", Owner: "root:wheel",
		Reasons: []mk.Reason{{ID: "loud", Text: "the first three lines are loud"}}, Pieces: pieces,
		Holds: patch.Ours,
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	var pack bytes.Buffer
	sum, _ := b.Write(&pack)

	// On a user's Mac: open the pack against the sha256 the signed release names, find the patch for the file that is
	// there, apply it into a new private file, and give that its name only when Apply returned no error.
	p, err := patch.Open(bytes.NewReader(pack.Bytes()), int64(pack.Len()), sum)
	if err != nil {
		fmt.Println(err)
		return
	}
	found, err := p.Find("example-recipe", "usr/share/example.txt", entry.Input)
	if err != nil {
		fmt.Println(err)
		return
	}
	var out bytes.Buffer
	res, err := found.Apply(ctx, patch.Memory{patch.InputName: apple}, &out)
	fmt.Println(err, bytes.Equal(out.Bytes(), wanted), res.Copied, res.Inserted)

	// Another file in its place is refused, in words a person reads.
	_, err = found.Apply(ctx, patch.Memory{patch.InputName: wanted}, &out)
	fmt.Println(err)
	// Output:
	// <nil> true 8579 21
	// usr/share/example.txt cannot be made: input is not the file the patch was made for: its sha256 is b95cd984a6d2aa042abc5fde50b5bec62b784ed91492985f6ce5bf40420598df, not 8f1b494ae84594ac0066e0f6e3bcc6de4b358f7571219935ed3562458eba1ee9
}
