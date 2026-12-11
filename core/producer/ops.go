package producer

import (
	"context"
	"os"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/worker"
)

// Canonical producer operation names registered in Registry.
const (
	// Assemble-time hooks & posts (System RW / System RO)
	OpKernelLink           = "kernel.link"
	OpCryptexSeal          = "cryptex.seal"
	OpCryptexPreflight     = "cryptex.preflight"
	OpRuntimeEmbed         = "runtime.embed"
	OpControlCenterGuards  = "controlcenter.guards"
	OpNativeIdentities     = "identity.native"
	OpFoldersSecure        = "folders.secure"
	OpHardwareApply        = "hardware.apply"
	OpHardwareIntelKDK     = "hardware.intel_kdk"
	OpAOTLook              = "aot.look"
	OpAOTInstall           = "aot.install"
	OpTahoeInstall         = "donor.tahoe.install"
	OpOpenCoreEarlyKexts   = "efi.opencore.early_kexts"
	OpOpenCoreGeneric      = "efi.opencore.generic"
	OpOpenCoreMergeBack    = "efi.opencore.merge_back"
	OpOpenCoreLiveText     = "efi.opencore.livetext"
	OpOpenCoreBindRepairs  = "efi.opencore.bind_repairs"
	OpOpenCoreAudit        = "efi.opencore.audit"
	OpOpenCoreDropAppleDbl = "efi.opencore.drop_appledouble"
	OpCachesIcons          = "caches.icons"
	OpCachesSeeds          = "caches.seeds"
	OpCachesShaderRequests = "caches.shader_requests"

	// Host-side input / donor / shader row builders
	OpDonorApple27         = "donor.apple27"
	OpDonorCompilerService = "donor.compilerservice"
	OpDonorKCBuilder       = "donor.kcbuilder"
	OpDonorKDKExpand       = "donor.kdk.expand"
	OpDonorKDKCheck        = "donor.kdk.check"
	OpDonorLiveText        = "donor.livetext"
	OpDonorMetal27         = "donor.metal27"
	OpDonorOCLP            = "donor.oclp"
	OpDonorTahoe           = "donor.tahoe"
	OpRuntimeArchive       = "runtime.archive"
	OpEFIMake              = "efi.make"
	OpEFIQEMUReference     = "efi.qemu_reference"
	OpMetalMetallib        = "metal.metallib"
	OpMetalQuad            = "metal.quad"
	OpMetalShaderRepair    = "metal.shader_repair"

	// Cross-family producer sub-operations invoked via Registry
	OpIdentityCarrier     = "identity.carrier"
	OpRuntimeCryptexEmbed = "runtime.cryptex_embed"
	OpRuntimeStamp        = "runtime.stamp"
	OpCodesigReserve      = "codesig.reserve"
	OpApple27Mount        = "donor.apple27.mount"

	// External worker helpers (KindHelper, verified against cryptex/conformance)
	OpHelperCacheRebuild = "helper.cache_rebuild"
	OpHelperShaderRepair = "helper.shader_repair"
	OpHelperAOT          = "helper.aot"
)

// OpenCoreConfigRel is the EFI-relative path to OpenCore's config.plist.
const OpenCoreConfigRel = "EFI/OC/config.plist"

// AOTToolRel is the System-relative path to the hao AOT generator binary.
const AOTToolRel = "usr/libexec/hao"

// AOTLibDirRel is the System-relative path to libhao dylibs used by the AOT generator.
const AOTLibDirRel = "usr/lib/hao"

// EFIRowName and EFIQEMURowName are the canonical input row names for EFI builds.
const (
	EFIRowName     = "efi_record"
	EFIQEMURowName = "qemu_reference_efi"
	EFIBaseOCLP    = "oclp"
	EFIBaseTested  = "tested"
	EFIOpenCore    = "opencore"
	EFIOCLPSource  = "oclp"
	EFIVirtualSMC  = "virtualsmc"
	EFIHFSPlus     = "hfsplus"
)

// HookContext carries structured inputs for assemble-time hook and post operations.
type HookContext struct {
	Recipe          string
	Phase           string // "prepare", "apply", or ""
	Folder          string // staged recipe folder (if any)
	SystemPath      string
	PrebootPath     string
	DataPath        string
	ESPPath         string
	SystemRoot      *os.Root
	PrebootRoot     *os.Root
	DataRoot        *os.Root
	ESPRoot         *os.Root
	PrebootDevice   string
	DataDevice      string
	Group           string
	WorkDir         string
	OutputDir       string
	DriverKitDir    string
	NativeDonorDir  string
	CacheFamilyDir  string
	CacheRecipeDir  string
	UserspaceDir    string
	SealedCacheDir  string
	KitInputsDigest string
	TargetModel     string // transitional: retired in Step 7 (D)
	TargetData      []byte // transitional: retired in Step 7 (D)
	WithPristine    func(ctx context.Context, use func(*os.Root) error) error
	RunTool         func(ctx context.Context, tool string, args ...string) error
	RunArgv         func(ctx context.Context, argv ...string) error
	RunApple        func(ctx context.Context, name string, args ...string) ([]byte, error)
	CheckPrivate    func(ctx context.Context, path string) (string, error)
	LintConfig      func(ctx context.Context) error
}

// CryptexPreflightRequest holds inputs for OpCryptexPreflight.
type CryptexPreflightRequest struct {
	CacheDir     string
	OverlayFiles string
	SystemDir    string
}

// HardwareApplyRequest holds inputs for OpHardwareApply.
type HardwareApplyRequest struct {
	Artifact string
	System   *os.Root
	Data     *os.Root
	Report   string
	UID      int
	GID      int
}

// HardwareApplyResult holds the JSON summary body from OpHardwareApply.
type HardwareApplyResult struct {
	Body []byte
}

// HardwareIntelKDKRequest holds inputs for OpHardwareIntelKDK.
type HardwareIntelKDKRequest struct {
	ExtensionsDir string
	OutDir        string
}

// HardwareIntelKDKResult holds the excluded and thinned bundle lists from OpHardwareIntelKDK.
type HardwareIntelKDKResult struct {
	Excluded []string
	Thinned  []string
}

// TahoeInstallRequest holds inputs for OpTahoeInstall.
type TahoeInstallRequest struct {
	ArtifactDir string
	TargetRoot  *os.Root
	Role        string
}

// AOTProgram describes one program checked or refreshed by AOT producers.
type AOTProgram struct {
	Path string
	UUID string
	Why  string
	Raw  any // opaque producer program record passed back to OpAOTInstall
}

// AOTHelperRequest is the typed JSON request dispatched to OpHelperAOT (aot-worker).
type AOTHelperRequest struct {
	Tool     string   `json:"tool"`
	LibDir   string   `json:"lib_dir"`
	CPU      string   `json:"cpu,omitempty"`
	Programs []string `json:"programs"`
	UUIDs    []string `json:"uuids"`
	Threads  int      `json:"threads,omitempty"`
}

// AOTLookRequest holds inputs for OpAOTLook.
type AOTLookRequest struct {
	SystemRoot *os.Root
}

// AOTLookResult holds the survey summary from OpAOTLook.
type AOTLookResult struct {
	Line    string
	Stale   []AOTProgram
	Missing []AOTProgram
}

// AOTInstallRequest holds inputs for OpAOTInstall.
type AOTInstallRequest struct {
	SystemRoot *os.Root
	ScratchDir string
	Programs   []AOTProgram
}

// CacheGenFile describes one generated file from OpCachesIcons/Seeds/ShaderRequests.
type CacheGenFile struct {
	RelPath string
	SHA256  string
	Size    int64
	Reason  string
}

// CacheGenRequest holds inputs for OpCachesIcons, OpCachesSeeds, and OpCachesShaderRequests.
type CacheGenRequest struct {
	ListPath   string
	SystemRoot string
	DataRoot   string
}

// CacheGenResult holds generated files from OpCachesIcons/Seeds/ShaderRequests.
type CacheGenResult struct {
	Files []CacheGenFile
}

// OpenCoreAuditRequest holds inputs for OpOpenCoreAudit and OpOpenCoreDropAppleDbl.
type OpenCoreAuditRequest struct {
	ESPRoot     *os.Root
	ReasonsRoot *os.Root
	TargetData  []byte
}

// KDKExpandRequest holds inputs for OpDonorKDKExpand.
type KDKExpandRequest struct {
	Image string
	Pin   artifact.Pin
	Work  string
	Out   string
}

// KDKCheckRequest holds inputs for OpDonorKDKCheck.
type KDKCheckRequest struct {
	KDKDir    string
	DonorPath string
}

// EFIArchive describes a pinned archive input for OpEFIMake.
type EFIArchive struct {
	Path string
	Pin  artifact.Pin
}

// EFIMakeRequest holds inputs for OpEFIMake.
type EFIMakeRequest struct {
	Record    string
	RecordPin artifact.Pin
	Base      string
	Name      string
	Settings  map[string]any
	Archives  map[string]EFIArchive
	Work      string
	Out       string
}

// EFIQEMURequest holds inputs for OpEFIQEMUReference.
type EFIQEMURequest struct {
	Out        string
	OpenCore   string
	OCLPSource string
	HFSPlus    string
	VirtualSMC string
	ConfigPath string
}

// Apple27Request holds inputs for OpDonorApple27.
type Apple27Request struct {
	Action    string // "userspace", "basesystem", "installer_art", "kernel"
	IPSW      string
	IPSWPin   artifact.Pin
	Tool      string
	ToolPin   artifact.Pin
	Work      string
	Commit    string
	Out       string
	Pin       artifact.Pin
	BasePath  string // for installer_art
	ImagePath string // for kernel (filesystem.dmg)
}

// RuntimeArchiveRequest holds inputs for OpRuntimeArchive.
type RuntimeArchiveRequest struct {
	Top     string
	Root    string
	X86     string
	Cryptex map[string]string
}

// RuntimeArchiveResult holds the log lines returned by OpRuntimeArchive.
type RuntimeArchiveResult struct {
	Log []string
}

// ShaderRepairWorkerRequest holds inputs for OpMetalShaderRepair (building the worker.Worker config).
type ShaderRepairWorkerRequest struct {
	Store artifact.RowStore
}

// ShaderRepairWorkerResult holds the constructed worker.Worker.
type ShaderRepairWorkerResult struct {
	Worker worker.Worker
}

// RowBuildRequest holds uniform inputs for host-side donor/shader row builders.
type RowBuildRequest struct {
	Top       string
	WorkDir   string
	Commit    string
	Rows      []string
	Store     artifact.RowStore
	ImagePath string
	OCLPPath  string
	KDKDir    string
	Repair    worker.Worker
	Extra     map[string]any
}

// CarrierEdit describes one byte edit inside a cache file planned by OpIdentityCarrier.
type CarrierEdit struct {
	Offset uint64
	Before []byte
	After  []byte
	Reason string
}

// CarrierFile groups edits for one cache file planned by OpIdentityCarrier.
type CarrierFile struct {
	Name  string
	Edits []CarrierEdit
}

// IdentityCarrierRequest is the Settings payload for OpIdentityCarrier.
type IdentityCarrierRequest struct {
	Cache *os.Root
	Row   *os.Root
}

// IdentityCarrierResult is the Output payload for OpIdentityCarrier.
type IdentityCarrierResult struct {
	Files []CarrierFile
	Text  string
	Data  string
	Stubs int
	Hooks [][2]string
}

// RuntimeCryptexEmbedRequest is the Settings payload for OpRuntimeCryptexEmbed.
type RuntimeCryptexEmbedRequest struct {
	PayloadDir  string
	CryptexName string
	MountDir    string
}

// RuntimeCryptexEmbedResult is the Output payload for OpRuntimeCryptexEmbed.
type RuntimeCryptexEmbedResult struct {
	Embedded int
	Already  int
}

// RuntimeStampRequest is the Settings payload for OpRuntimeStamp.
type RuntimeStampRequest struct {
	KC   []byte
	Exe  []byte
	Kext string
}

// RuntimeStampResult is the Output payload for OpRuntimeStamp.
type RuntimeStampResult struct {
	Stamped []byte
	Line    string
}

// CodesigReserveRequest is the Settings payload for OpCodesigReserve.
type CodesigReserveRequest struct {
	Bytes []byte
}

// CodesigReserveResult is the Output payload for OpCodesigReserve.
type CodesigReserveResult struct {
	Bytes []byte
}

// MountRequest is the Settings payload for OpApple27Mount.
type MountRequest struct {
	WorkDir   string
	ImagePath string
	Options   []string
	Use       func(*os.Root) error
}
