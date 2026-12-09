package assemble

import (
	"slices"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

// A kit's set with the hao runtime gets the AOT caches step after its last recipe, before the snapshot: at the end of
// the recipes, or of the cache's install layer when the set rebuilds the cache. A set without the runtime, or a
// configuration that is not a kit's, has none.
func TestAOTCachesFollowTheLastRecipe(t *testing.T) {
	dir := t.TempDir()
	c := fixtureConfig(t, dir)
	hooks := slices.Clone(c.raw.List("hooks"))
	hooks = append(hooks, pyjson.New().Set("name", "hao-runtime").Set("kc_hook", "/staged/hao-runtime/kc-hook.sh"),
		pyjson.New().Set("name", "golden-gate-native-identities").Set("kc_hook", "/staged/ids/kc-hook.sh"))
	b := &Build{Config: c.with("hooks", hooks), Runner: &imageFake{}, CheckKit: Unchecked("a test"), VolGroup: "/staged/volgroup"}
	a, _, err := b.prepare()
	must(t, err)
	if slices.Contains(itemSteps(a.items["recipes"]), stepAOT) {
		t.Fatal("a configuration that is not a kit's has no AOT step")
	}
	b.Config.kitDir = "/kit"
	a, _, err = b.prepare()
	must(t, err)
	got := itemSteps(a.items["recipes"])
	if got[len(got)-1] != stepAOT || got[len(got)-2] != "recipe golden-gate-native-identities" {
		t.Fatalf("recipes: %v", got)
	}
	// with the cache rebuild: at the end of its install layer
	split := append(slices.Clone(hooks[:2]), pyjson.New().Set("name", cacheRecipe).Set("kc_hook", "/staged/cache/kc-hook.sh"))
	b.Config = c.with("hooks", append(split, hooks[2:]...)).with("cache_rebuild_hook", cacheRecipe)
	b.Config.kitDir = "/kit"
	a, _, err = b.prepare()
	must(t, err)
	if got := itemSteps(a.items["cache-install"]); got[len(got)-1] != stepAOT || slices.Contains(itemSteps(a.items["recipes"]), stepAOT) {
		t.Fatalf("cache-install: %v; recipes: %v", got, itemSteps(a.items["recipes"]))
	}
	plan, err := b.Plan()
	must(t, err)
	var ids []string
	for _, s := range plan.Steps {
		ids = append(ids, string(s.ID))
	}
	at := slices.Index(ids, stepAOT)
	if at < 0 || ids[at+1] != "snapshot" {
		t.Fatalf("the AOT step is not just before the snapshot: %v", ids)
	}
	// no runtime, no step
	b.Config = c
	b.Config.kitDir = "/kit"
	a, _, err = b.prepare()
	must(t, err)
	for layer, items := range a.items {
		if slices.Contains(itemSteps(items), stepAOT) {
			t.Fatalf("%s has an AOT step without the runtime", layer)
		}
	}
}
