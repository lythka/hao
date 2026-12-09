package root

import (
	"testing"
)

func TestAssembleRequestValidation(t *testing.T) {
	valid := &assembleRequest{
		KitDir:   "/tmp/kit",
		LocalDir: "/tmp/local",
		VolGroup: "/tmp/volgroup",
		Finish:   []string{"firmlinks", "snapshot"},
	}
	if err := valid.check(); err != nil {
		t.Fatalf("valid request rejected: %v", err)
	}
	badCases := []*assembleRequest{
		nil,
		{KitDir: "relative/kit", LocalDir: "/tmp/local", VolGroup: "/tmp/volgroup"},
		{KitDir: "/tmp/kit/../evil", LocalDir: "/tmp/local", VolGroup: "/tmp/volgroup"},
		{KitDir: "/tmp/kit", LocalDir: "/tmp/local\n", VolGroup: "/tmp/volgroup"},
		{KitDir: "/tmp/kit", LocalDir: "/tmp/local", VolGroup: ""},
		{KitDir: "/tmp/kit", LocalDir: "/tmp/local", VolGroup: "/tmp/volgroup", Finish: []string{"firmlinks"}},
		{KitDir: "/tmp/kit", LocalDir: "/tmp/local", VolGroup: "/tmp/volgroup", Finish: []string{"unknown"}},
	}
	for i, tc := range badCases {
		if err := tc.check(); err == nil {
			t.Errorf("case %d: expected error for %+v", i, tc)
		}
	}
}
