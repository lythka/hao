package producer

import "github.com/lythka/hao/core/delta"

// Canonical operation names for pure (Spec.Pure == true) producers that take
// ONLY read-only Views + typed Settings + private StageDir and return Artifacts + Delta.
const (
	OpPureEditFile      = "edit.file"
	OpPureKernelStage   = "kernel.stage"
	OpPureCachesIcons   = "caches.icons.pure"
	OpPureCachesSeeds   = "caches.seeds.pure"
	OpPureCachesShaders = "caches.shaders.pure"
)

// PureEditSettings configures OpPureEditFile ("edit.file").
// Contains strictly declarative edit data — never model/OS names or mutable handles.
type PureEditSettings struct {
	Part        delta.Part `json:"part"`
	Path        string     `json:"path"`
	Patch       string     `json:"patch"`
	Mode        string     `json:"mode,omitempty"`
	Reason      string     `json:"reason,omitempty"`
	Op          string     `json:"op"` // "write", "replace", "plist.set"
	OldBytes    []byte     `json:"old_bytes,omitempty"`
	NewBytes    []byte     `json:"new_bytes,omitempty"`
	PlistKey    []string   `json:"plist_key,omitempty"`
	PlistValue  any        `json:"plist_value,omitempty"`
	OriginKind  string     `json:"origin_kind,omitempty"`
	OriginName  string     `json:"origin_name,omitempty"`
}

// PureKernelStageSettings configures OpPureKernelStage ("kernel.stage").
type PureKernelStageSettings struct {
	SourcePath string `json:"source_path"` // relative path inside Views["kernel"]
	DestPath   string `json:"dest_path"`   // relative path inside System (default System/Library/Kernels/kernel)
	Patch      string `json:"patch"`
	Mode       string `json:"mode,omitempty"`
}

// PureCacheSettings configures pure cache producers (OpPureCachesIcons/Seeds/Shaders).
type PureCacheSettings struct {
	ListRelPath string `json:"list_rel_path"` // relative path inside Views["requests"]
	Patch       string `json:"patch"`
}
