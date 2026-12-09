package install

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/report"
)

const csrAllowUnrestrictedFS uint32 = 0x2

var reAMFIRelaxed = regexp.MustCompile(`(^|\s)(amfi_get_out_of_my_way=(1|0x1)|amfi=0x80)(\s|$)`)

// EnvironmentRefusal returns why this Mac cannot assemble onto a disk or local image, or "" when it can.
// Matches tools/hao/src/builder.py environment_refusal().
func EnvironmentRefusal(ctx context.Context, host engine.Host, euid int, finish, elevated bool) string {
	if euid != 0 && !elevated {
		return "not running as root"
	}
	if finish {
		return ""
	}
	csr, ok := report.ReadCSR(ctx, host)
	if !ok || csr&csrAllowUnrestrictedFS == 0 {
		return "System Integrity Protection's filesystem protection is on"
	}
	out, err := host.Run(ctx, "nvram", "boot-args")
	args := ""
	if err == nil {
		if _, after, found := strings.Cut(string(out), "\t"); found {
			args = strings.TrimSpace(after)
		}
	}
	if !reAMFIRelaxed.MatchString(args) {
		return "AMFI is not relaxed (no amfi_get_out_of_my_way=1 boot argument)"
	}
	return ""
}

// CheckInstallEnvironment stops with ExitRefused (5) when the Recovery environment does not meet root/SIP/AMFI rules.
func CheckInstallEnvironment(ctx context.Context, host engine.Host, euid int, internal bool) error {
	why := EnvironmentRefusal(ctx, host, euid, false, false)
	if why == "" {
		return nil
	}
	if internal {
		return stopErr(ExitRefused, "macOS 27 can be installed only from the USB installer",
			why, "nothing was written to any disk",
			"Start this Mac from the USB installer: hold Option while it starts and choose EFI Boot. The installer opens on its own.")
	}
	return stopErr(ExitRefused, "this Mac cannot build onto a disk: "+why,
		"the build formats APFS and makes firmlinks, which macOS allows only with System Integrity Protection and AMFI relaxed, as in the installer's Recovery",
		"nothing was written to any disk",
		"start the Mac from the hao installer and run hao install there")
}

// SecurityStatement reads tools/hao/data/security-statement.txt verbatim (whitespace-normalized).
// Stops with ExitIntegrity (4) if missing or empty.
func SecurityStatement(top string) (string, error) {
	p := filepath.Join(top, "tools", "hao", "data", "security-statement.txt")
	b, err := os.ReadFile(p)
	if err != nil {
		return "", stopErr(ExitIntegrity, fmt.Sprintf("the reduced-security statement is missing (%s)", p),
			"hao shows it before anything is erased", "nothing was written")
	}
	text := strings.Join(strings.Fields(string(b)), " ")
	if text == "" {
		return "", stopErr(ExitIntegrity, fmt.Sprintf("the reduced-security statement is missing (%s)", p),
			"hao shows it before anything is erased", "nothing was written")
	}
	return text, nil
}

// EnsureOwnership makes files created under PLACE read as owned by EUID.
// Recovery mounts HAO "noowners" (files read as uid 99), which breaks later ownership checks;
// runs `diskutil enableOwnership <mount>` if needed and re-tests before erasing anything.
// Returns (enabled, err).
func EnsureOwnership(ctx context.Context, host engine.Host, place string, euid int, ownerFn func(string) (int, error)) (bool, error) {
	dir, err := resolvePath(place)
	if err != nil {
		dir = place
	}
	for {
		st, serr := os.Stat(dir)
		if serr == nil && st.IsDir() {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	if ownerFn == nil {
		ownerFn = newFileOwner
	}
	got, err := ownerFn(dir)
	if err != nil {
		return false, stopErr(ExitFailed, "the USB drive could not save a test file",
			"the installation keeps its working files on the USB installer", "nothing was written to any disk",
			"Make the USB installer again, then retry.")
	}
	if got == euid {
		return false, nil
	}
	mount := mountPointOf(dir)
	_, _ = host.Run(ctx, "diskutil", "enableOwnership", mount)
	after, err := ownerFn(dir)
	if err != nil || after != euid {
		return false, stopErr(ExitFailed, "the USB drive cannot keep the file permissions needed for installation",
			fmt.Sprintf("%s still reports uid %d instead of %d", mount, after, euid), "nothing was erased",
			"Make the USB installer again, then retry.")
	}
	return true, nil
}

func newFileOwner(dir string) (int, error) {
	f, err := os.CreateTemp(dir, ".hao-owner-")
	if err != nil {
		return -1, err
	}
	name := f.Name()
	st, serr := f.Stat()
	_ = f.Close()
	_ = os.Remove(name)
	if serr != nil {
		return -1, serr
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return -1, fmt.Errorf("missing stat_t for %s", name)
	}
	return int(sys.Uid), nil
}

func mountPointOf(dir string) string {
	cur, err := filepath.Abs(dir)
	if err != nil {
		return dir
	}
	st, err := os.Stat(cur)
	if err != nil {
		return cur
	}
	dev := statDev(st)
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return cur
		}
		pst, err := os.Stat(parent)
		if err != nil || statDev(pst) != dev {
			return cur
		}
		cur = parent
	}
}

func statDev(st os.FileInfo) uint64 {
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		return uint64(sys.Dev)
	}
	return 0
}

// FindVolGroup locates the volgroup binary (src/host-tools/pristine-tools/volgroup.c).
// HAO_VOLGROUP from the environment is only accepted when not running as root.
func FindVolGroup(explicit, kitDir, exePath string, euid int, env map[string]string) string {
	var places []string
	if explicit != "" {
		places = append(places, explicit)
	}
	if euid != 0 && env["HAO_VOLGROUP"] != "" {
		places = append(places, env["HAO_VOLGROUP"])
	}
	if kitDir != "" {
		places = append(places,
			filepath.Join(kitDir, "assembly-source", "volgroup"),
			filepath.Join(kitDir, "pristine", "volgroup"),
		)
	}
	if exePath != "" {
		places = append(places, filepath.Join(filepath.Dir(exePath), "volgroup"))
	}
	places = append(places, "/usr/local/hao/bin/volgroup")
	for _, p := range places {
		if isExecutable(p) {
			return p
		}
	}
	return ""
}

// FindFL locates the firmlink tool (`fl`). HAO_FL is ignored as root.
func FindFL(explicit, kitDir, exePath string, euid int, env map[string]string) string {
	var places []string
	if explicit != "" {
		places = append(places, explicit)
	}
	if euid != 0 && env["HAO_FL"] != "" {
		places = append(places, env["HAO_FL"])
	}
	places = append(places, "/usr/local/hao/bin/fl")
	if kitDir != "" {
		places = append(places, filepath.Join(kitDir, "pristine", "fl"))
	}
	if exePath != "" {
		places = append(places, filepath.Join(filepath.Dir(exePath), "fl"))
	}
	for _, p := range places {
		if isExecutable(p) {
			return p
		}
	}
	return ""
}

// FindSSDInstall locates ssdinstall (and ssdpush-agent beside it). HAO_SSDINSTALL is ignored as root.
func FindSSDInstall(explicit, stickDir string, euid int, env map[string]string) string {
	var places []string
	if explicit != "" {
		places = append(places, explicit)
	}
	if euid != 0 && env["HAO_SSDINSTALL"] != "" {
		places = append(places, env["HAO_SSDINSTALL"])
	}
	places = append(places, "/usr/local/ssdtools/ssdinstall")
	if stickDir != "" {
		places = append(places, filepath.Join(stickDir, "ssdtools", "ssdinstall"))
	}
	for _, p := range places {
		if isExecutable(p) {
			return p
		}
	}
	return ""
}
