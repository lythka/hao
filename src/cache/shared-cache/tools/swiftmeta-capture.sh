#!/bin/sh
# Capture every Swift runtime metadata request of one process, from its launch, on the target (macOS 27 x86_64).
# Runs as root from a bundle made on the host by `make capture-plan`. Needs /bin/sh, sed, dtrace and vmmap only:
# no compiled helper and no Python. SIP must allow dtrace (0x20) and task_for_pid (0x4).
#
#   capture.sh --process NAME --out DIR [--relaunch SERVICE | --open APP] [--mode wait|stop|early|attach] [--pid PID]
#              [--seconds N] [--scenario TEXT] [--image-rev REV] [--user UID] [--hao-env NAME]... [--bind-only]
#   capture.sh --bind-only --template FILE --out DIR    binds another template of the same cache (runtime-probes'
#                                                       runtime.d) to this boot: no compiled binder needed
#
# wait (default): `dtrace -W NAME` stops the process at its exec and enables the probes before it runs.
# stop: a first dtrace stops the process at exec-success, a second grabs it with -p and sends SIGCONT from BEGIN.
# early: as stop, but stopped at its first bsdthread_register (libSystem's initializer, after dyld has mapped its
# images and before any Swift code runs): on 26B131 probes enabled at exec (wait, stop) never fire.
# attach: -p PID on a running process (a warm capture: requests made before it are not seen).
# --relaunch gui/501/com.apple.controlcenter restarts that launchd service once dtrace waits (launchctl kickstart -k).
# --open APP (with --user UID) quits a running NAME, then opens APP (`open -a`) as that user once dtrace waits.
# NAME is the process name dtrace sees (letters, digits, space, dot, dash, underscore; e.g. "System Settings").
# --hao-env HAO_BRIDGE_STATS (or HAO_SWIFT_KEYS) is set in the user's launchd domain for the launch and unset after;
# hao's log lines written during the capture are kept beside the trace.
set -u

fail() { echo "capture.sh: $*" >&2; exit 1; }
usage() { sed -n '2,20s/^# \{0,1\}//p' "$0"; exit "${1:-2}"; }

here=$(cd "$(dirname "$0")" && pwd)
DTRACE=${SWIFTMETA_DTRACE:-dtrace}
VMMAP=${SWIFTMETA_VMMAP:-vmmap}
LAUNCHCTL=${SWIFTMETA_LAUNCHCTL:-launchctl}
OPEN=${SWIFTMETA_OPEN:-/usr/bin/open}
HAO_LOGS=${SWIFTMETA_HAO_LOGS:-/private/var/log/hao}

process='' mode=wait pid='' seconds='' scenario='' out='' relaunch='' uid='' image_rev='' envs='' bind_only=0 app=''
template=''
while [ $# -gt 0 ]; do
    case $1 in
        --process) process=$2; shift 2 ;;
        --mode) mode=$2; shift 2 ;;
        --pid) pid=$2; shift 2 ;;
        --seconds) seconds=$2; shift 2 ;;
        --scenario) scenario=$2; shift 2 ;;
        --out) out=$2; shift 2 ;;
        --relaunch) relaunch=$2; shift 2 ;;
        --open) app=$2; shift 2 ;;
        --user) uid=$2; shift 2 ;;
        --image-rev) image_rev=$2; shift 2 ;;
        --hao-env) envs="$envs $2"; shift 2 ;;
        --bind-only) bind_only=1; shift ;;
        --template) template=$2; shift 2 ;;
        -h|--help) usage 0 ;;
        *) usage 2 ;;
    esac
done
[ -n "$out" ] || usage 2
[ -n "$template" ] && [ "$bind_only" != 1 ] && fail "--template binds only (with --bind-only)"
[ -n "$template" ] || template="$here/capture.d.template"
[ -f "$template" ] || fail "no template $template"
[ "$bind_only" = 1 ] && [ -z "$process" ] && [ -z "$pid" ] && mode=bind
case $mode in
    bind) ;;
    wait|stop|early) [ -n "$process" ] || fail "--process is required for --mode $mode" ;;
    attach) [ -n "$pid" ] || fail "--pid is required for --mode attach" ;;
    *) fail "unknown mode $mode" ;;
esac
case $process in *[!A-Za-z0-9\ ._-]*) fail "process name: letters, digits, space, dot, dash, underscore" ;; esac
case $pid in *[!0-9]*) fail "--pid must be a number" ;; esac
[ -f "$here/bundle.env" ] || fail "no bundle.env beside capture.sh"
. "$here/bundle.env"
seconds=${seconds:-$TRACE_SECONDS}
case $seconds in ''|*[!0-9]*) fail "--seconds must be a number" ;; esac
scenario=$(printf '%s' "$scenario" | tr -cd 'A-Za-z0-9 ._,:+-')
image_rev=$(printf '%s' "$image_rev" | tr -cd 'A-Za-z0-9._-')
relaunch=$(printf '%s' "$relaunch" | tr -cd 'A-Za-z0-9/._-')
case $app in *[!A-Za-z0-9\ ._/-]*) fail "--open: letters, digits, space, dot, dash, underscore, slash" ;; esac
[ -n "$app" ] && [ -n "$relaunch" ] && fail "give --relaunch or --open, not both"
[ -n "$app" ] && [ -z "$uid" ] && fail "--open needs --user UID (the user who opens it)"
for name in $envs; do
    case $name in HAO_BRIDGE_STATS|HAO_SWIFT_KEYS) ;; *) fail "--hao-env: $name is not allowed" ;; esac
done
if [ -n "$envs" ] && [ -z "$uid" ]; then fail "--hao-env needs --user UID (the launchd domain of the service)"; fi
[ -e "$out" ] && fail "$out exists"
mkdir -p "$out" || fail "cannot create $out"

# The cache slide of this boot. Every x86_64 process maps the same shared region, so this shell's own map gives
# it. The capture keeps the target's map too; the host census refuses a trace whose slide differs.
start=$("$VMMAP" -w $$ 2>/dev/null | sed -n "s|^$ANCHOR_SEGMENT  *\([0-9a-f]*\)-[0-9a-f]* .* $ANCHOR_PATH\$|\1|p" | head -n 1)
[ -n "$start" ] || fail "cannot find $ANCHOR_SEGMENT of $ANCHOR_PATH in vmmap"
slide=$(( 0x$start - 0x$ANCHOR_ADDRESS ))
if [ "$slide" -lt 0 ] || [ $(( slide % 4096 )) -ne 0 ]; then fail "implausible slide $slide"; fi
grep -o 'CACHEADDR_[0-9a-f]*_END' "$template" | sort -u | sed 's/^CACHEADDR_\(.*\)_END$/\1/' |
while read -r a; do
    printf 's/CACHEADDR_%s_END/%x/g\n' "$a" $(( 0x$a + slide ))
done > "$out/bind.sed"
printf 's/cg_seconds>=[0-9]*/cg_seconds>=%s/\n' "$seconds" >> "$out/bind.sed"
bound=$(basename "$template" .template)
sed -f "$out/bind.sed" "$template" > "$out/$bound"
if grep -q CACHEADDR_ "$out/$bound"; then fail "unbound address left in $bound"; fi
cp "$here/profile.json" "$out/profile.json"
printf '%x\n' "$slide" > "$out/slide.txt"
if [ "$bind_only" = 1 ]; then echo "$out/$bound"; exit 0; fi

[ "$(id -u)" = 0 ] || fail "run as root"
command -v "$DTRACE" >/dev/null || fail "no dtrace"

started=$(date -u +%Y-%m-%dT%H:%M:%SZ)
logs="$HAO_LOGS/console.log"
[ -n "$uid" ] && logs="$logs $HAO_LOGS/user/$uid/console.log"
offsets=''
for log in $logs; do
    size=0
    [ -f "$log" ] && size=$(wc -c < "$log" | tr -d ' ')
    offsets="$offsets $size"
done
for name in $envs; do "$LAUNCHCTL" asuser "$uid" "$LAUNCHCTL" setenv "$name" 1 || fail "cannot set $name"; done
cleanup() { for name in $envs; do "$LAUNCHCTL" asuser "$uid" "$LAUNCHCTL" unsetenv "$name"; done; }
trap cleanup EXIT INT TERM

relaunch_service() {
    [ -n "$relaunch" ] || [ -n "$app" ] || return 0
    sleep 3                                  # dtrace compiles the script and starts waiting
    if [ -n "$relaunch" ]; then
        "$LAUNCHCTL" kickstart -k "$relaunch" > "$out/relaunch.txt" 2>&1
    else
        user=$(id -un "$uid") || fail "no user $uid"
        "$LAUNCHCTL" asuser "$uid" sudo -u "$user" "$OPEN" -a "$app" > "$out/relaunch.txt" 2>&1
    fi
}

if [ -n "$app" ] && pkill -x "$process" 2>/dev/null; then
    n=0
    while pgrep -x "$process" >/dev/null 2>&1 && [ $n -lt 10 ]; do sleep 1; n=$((n + 1)); done
    pkill -9 -x "$process" 2>/dev/null
fi

status=0
case $mode in
    wait)
        "$DTRACE" -W "$process" -s "$out/capture.d" -o "$out/trace.txt" 2> "$out/dtrace.err" &
        dpid=$!
        relaunch_service
        wait $dpid || status=$? ;;
    stop|early)
        point="proc:::exec-success"
        [ "$mode" = early ] && point="syscall::bsdthread_register:entry"
        "$DTRACE" -q -w -n "$point /execname == \"$process\"/ { stop(); printf(\"%d\\n\", pid); exit(0); }" \
            -o "$out/stopped.txt" 2> "$out/stop.err" &
        spid=$!
        relaunch_service
        wait $spid || fail "exec stop failed (see stop.err)"
        pid=$(sed -n '/^[0-9][0-9]*$/p' "$out/stopped.txt" | head -n 1)
        [ -n "$pid" ] || fail "no stopped process"
        "$DTRACE" -w -p "$pid" -s "$out/capture.d" -n "dtrace:::BEGIN { system(\"/bin/kill -CONT %d\", \$target); }" \
            -o "$out/trace.txt" 2> "$out/dtrace.err" || status=$? ;;
    attach)
        "$DTRACE" -p "$pid" -s "$out/capture.d" -o "$out/trace.txt" 2> "$out/dtrace.err" || status=$? ;;
esac
ended=$(date -u +%Y-%m-%dT%H:%M:%SZ)

[ -n "$pid" ] || pid=$(sed -n 's/^P	\([0-9][0-9]*\)$/\1/p' "$out/trace.txt" 2>/dev/null | head -n 1)
alive=false
if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
    alive=true
    "$VMMAP" -w "$pid" > "$out/vmmap.txt" 2> "$out/vmmap.err"
    # Segments with a path, as `SEGMENT START-END PATH`: dyld's images and the guest images hao maps itself.
    sed -n 's|^\(__[A-Za-z_]*\)  *\([0-9a-f]*-[0-9a-f]*\) .* SM=[A-Z]*  *\(/.*\)$|\1 \2 \3|p' \
        "$out/vmmap.txt" > "$out/images.txt"
fi

set -- $offsets
for log in $logs; do
    name=hao-console.log
    [ "$log" = "$HAO_LOGS/console.log" ] || name=hao-user-console.log
    [ -f "$log" ] && tail -c +$(( $1 + 1 )) "$log" > "$out/$name"
    shift
done
if [ -n "$pid" ]; then
    cat "$out"/hao-*console.log 2>/dev/null | grep -F "[$pid]" > "$out/hao-process.log"
fi

build=$(sw_vers -buildVersion 2>/dev/null)
csr=$(csrutil status 2>/dev/null | head -n 1 | tr -cd 'A-Za-z0-9 .:()_-')
envs_json=$(for name in $envs; do printf '"%s",' "$name"; done | sed 's/,$//')
cat > "$out/meta.json" <<EOF
{
  "schema": 1,
  "kind": "swift-runtime-capture-run",
  "process": "$process",
  "pid": ${pid:-null},
  "alive_after": $alive,
  "scenario": "$scenario",
  "mode": "$mode",
  "relaunch": "$relaunch",
  "open": "$app",
  "seconds": $seconds,
  "cache_uuid": "$CACHE_UUID",
  "slide": "$(cat "$out/slide.txt")",
  "profile_sha256": "$PROFILE_SHA256",
  "image_revision": "$image_rev",
  "os_build": "$build",
  "csr": "$csr",
  "hao_env": [$envs_json],
  "started": "$started",
  "ended": "$ended",
  "dtrace_status": $status
}
EOF
echo "$out"
exit $status
