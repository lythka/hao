//go:build darwin

package jobs

import (
	"math"
	"os"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/lythka/hao/internal/core/work"
	"golang.org/x/sys/unix"
)

const (
	sysProcInfo          = 336
	procInfoCallListPIDs = 1
	procInfoCallPIDInfo  = 2
	procInfoCallRusage   = 9
	procPPIDOnly         = 6
	procPIDTaskInfo      = 4
	flavorRusageV4       = 4

	sampleInterval = 200 * time.Millisecond
)

type rusageInfoV4 struct {
	UUID                   [16]byte
	UserTime               uint64
	SystemTime             uint64
	PkgIdleWkups           uint64
	InterruptWkups         uint64
	Pageins                uint64
	WiredSize              uint64
	ResidentSize           uint64
	PhysFootprint          uint64
	ProcStartAbstime       uint64
	ProcExitAbstime        uint64
	ChildUserTime          uint64
	ChildSystemTime        uint64
	ChildPkgIdleWkups      uint64
	ChildInterruptWkups    uint64
	ChildPageins           uint64
	ChildElapsedAbstime    uint64
	DiskIOBytesRead        uint64
	DiskIOBytesWritten     uint64
	CPUTimeQoSDefault      uint64
	CPUTimeQoSMaintenance  uint64
	CPUTimeQoSBackground   uint64
	CPUTimeQoSUtility      uint64
	CPUTimeQoSLegacy       uint64
	CPUTimeQoSUserInit     uint64
	CPUTimeQoSUserInteract uint64
	BilledSystemTime       uint64
	ServicedSystemTime     uint64
	LogicalWrites          uint64
	LifetimeMaxFootprint   uint64
	Instructions           uint64
	Cycles                 uint64
	BilledEnergy           uint64
	ServicedEnergy         uint64
	IntervalMaxFootprint   uint64
	RunnableTime           uint64
}

type procTaskInfo struct {
	VirtualSize      uint64
	ResidentSize     uint64
	TotalUser        uint64
	TotalSystem      uint64
	ThreadsUser      uint64
	ThreadsSystem    uint64
	Policy           int32
	Faults           int32
	Pageins          int32
	CowFaults        int32
	MessagesSent     int32
	MessagesReceived int32
	SyscallsMach     int32
	SyscallsUnix     int32
	CSW              int32
	ThreadNum        int32
	NumRunning       int32
	Priority         int32
}

func readProcRusage(pid int) (rusageInfoV4, bool) {
	var ru rusageInfoV4
	_, _, errno := syscall.Syscall6(sysProcInfo, procInfoCallRusage, uintptr(pid), flavorRusageV4, 0, uintptr(unsafe.Pointer(&ru)), 0)
	return ru, errno == 0
}

func readProcTaskInfo(pid int) (procTaskInfo, bool) {
	var ti procTaskInfo
	r1, _, errno := syscall.Syscall6(sysProcInfo, procInfoCallPIDInfo, uintptr(pid), procPIDTaskInfo, 0, uintptr(unsafe.Pointer(&ti)), unsafe.Sizeof(ti))
	return ti, errno == 0 && r1 > 0
}

func listChildPIDs(ppid int) []int {
	var buf [256]int32
	r1, _, errno := syscall.Syscall6(sysProcInfo, procInfoCallListPIDs, procPPIDOnly, uintptr(ppid), 0, uintptr(unsafe.Pointer(&buf[0])), unsafe.Sizeof(buf))
	if errno != 0 || r1 <= 0 {
		return nil
	}
	n := min(int(r1)/4, len(buf))
	out := make([]int, 0, n)
	for i := range n {
		if buf[i] > 0 {
			out = append(out, int(buf[i]))
		}
	}
	return out
}

// descendantPIDs returns all live descendants of rootPID (excluding rootPID).
func descendantPIDs(rootPID int) []int {
	seen := map[int]bool{rootPID: true}
	queue := []int{rootPID}
	var out []int
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, child := range listChildPIDs(cur) {
			if !seen[child] {
				seen[child] = true
				out = append(out, child)
				queue = append(queue, child)
			}
		}
	}
	return out
}

func readRusageCPU() (userSec, sysSec float64, childMaxRSS uint64) {
	var self, child unix.Rusage
	if unix.Getrusage(unix.RUSAGE_SELF, &self) == nil {
		userSec += timevalSec(self.Utime)
		sysSec += timevalSec(self.Stime)
	}
	if unix.Getrusage(unix.RUSAGE_CHILDREN, &child) == nil {
		userSec += timevalSec(child.Utime)
		sysSec += timevalSec(child.Stime)
		if child.Maxrss > 0 {
			childMaxRSS = uint64(child.Maxrss)
		}
	}
	return userSec, sysSec, childMaxRSS
}

func timevalSec(tv unix.Timeval) float64 {
	return float64(tv.Sec) + float64(tv.Usec)/1e6
}

func round3(v float64) float64 {
	if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*1000) / 1000
}

type procKey struct {
	pid       int
	startTime uint64
}

type procSnap struct {
	diskRead     uint64
	diskWrite    uint64
	logicalWrite uint64
	physFoot     uint64
	maxFoot      uint64
	threads      int
}

type spanTracker struct {
	sampler         *procSampler
	start           time.Time
	startUser       float64
	startSys        float64
	startChildMax   uint64
	startSelf       procSnap
	baseDesc        map[procKey]procSnap
	seenDesc        map[procKey]procSnap
	peakMem         uint64
	peakThreads     int
	peakChildLifeFP uint64
}

// procSampler samples this process and its live descendants at a low cadence while any step or span is active.
type procSampler struct {
	pid    int
	mu     sync.Mutex
	active map[*spanTracker]struct{}
	closed bool
	wake   chan struct{}
	stop   chan struct{}
	done   chan struct{}
	once   sync.Once
}

func newProcSampler() *procSampler {
	return &procSampler{
		pid:    os.Getpid(),
		active: map[*spanTracker]struct{}{},
		wake:   make(chan struct{}, 1),
		stop:   make(chan struct{}),
		done:   make(chan struct{}),
	}
}

func (s *procSampler) ensureStarted() {
	s.once.Do(func() {
		go s.loop()
	})
}

func (s *procSampler) close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	started := false
	s.once.Do(func() { started = true })
	close(s.stop)
	s.mu.Unlock()
	if !started {
		<-s.done
	}
}

func (s *procSampler) loop() {
	defer close(s.done)
	tick := time.NewTicker(sampleInterval)
	defer tick.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-tick.C:
			s.mu.Lock()
			hasActive := len(s.active) > 0
			s.mu.Unlock()
			if hasActive {
				s.sampleOnce()
			}
		case <-s.wake:
		}
	}
}

func (s *procSampler) readSelf() procSnap {
	var snap procSnap
	if ru, ok := readProcRusage(s.pid); ok {
		snap.diskRead = ru.DiskIOBytesRead
		snap.diskWrite = ru.DiskIOBytesWritten
		snap.logicalWrite = ru.LogicalWrites
		snap.physFoot = ru.PhysFootprint
		snap.maxFoot = ru.LifetimeMaxFootprint
	}
	if ti, ok := readProcTaskInfo(s.pid); ok && ti.ThreadNum > 0 {
		snap.threads = int(ti.ThreadNum)
	}
	return snap
}

func (s *procSampler) readTree() (procSnap, map[procKey]procSnap) {
	self := s.readSelf()
	desc := map[procKey]procSnap{}
	for _, cpid := range descendantPIDs(s.pid) {
		ru, ok := readProcRusage(cpid)
		if !ok {
			continue // EPERM (e.g. root-owned child from non-root process) or already exited
		}
		sn := procSnap{
			diskRead:     ru.DiskIOBytesRead,
			diskWrite:    ru.DiskIOBytesWritten,
			logicalWrite: ru.LogicalWrites,
			physFoot:     ru.PhysFootprint,
			maxFoot:      ru.LifetimeMaxFootprint,
		}
		if ti, ok := readProcTaskInfo(cpid); ok && ti.ThreadNum > 0 {
			sn.threads = int(ti.ThreadNum)
		}
		desc[procKey{pid: cpid, startTime: ru.ProcStartAbstime}] = sn
	}
	return self, desc
}

func (s *procSampler) sampleOnce() (procSnap, map[procKey]procSnap) {
	self, desc := s.readTree()
	treeMem := self.physFoot
	treeThreads := self.threads
	for _, sn := range desc {
		treeMem += sn.physFoot
		treeThreads += sn.threads
	}
	s.mu.Lock()
	for sp := range s.active {
		if treeMem > sp.peakMem {
			sp.peakMem = treeMem
		}
		if treeThreads > sp.peakThreads {
			sp.peakThreads = treeThreads
		}
		for k, sn := range desc {
			prev := sp.seenDesc[k]
			if sn.diskRead > prev.diskRead {
				prev.diskRead = sn.diskRead
			}
			if sn.diskWrite > prev.diskWrite {
				prev.diskWrite = sn.diskWrite
			}
			if sn.logicalWrite > prev.logicalWrite {
				prev.logicalWrite = sn.logicalWrite
			}
			if sn.physFoot > prev.physFoot {
				prev.physFoot = sn.physFoot
			}
			if sn.maxFoot > prev.maxFoot {
				prev.maxFoot = sn.maxFoot
			}
			if sn.threads > prev.threads {
				prev.threads = sn.threads
			}
			sp.seenDesc[k] = prev
			if _, existed := sp.baseDesc[k]; !existed && sn.maxFoot > sp.peakChildLifeFP {
				sp.peakChildLifeFP = sn.maxFoot
			}
		}
	}
	s.mu.Unlock()
	return self, desc
}

func (s *procSampler) openSpan(now time.Time) *spanTracker {
	if s == nil {
		return nil
	}
	userSec, sysSec, childMax := readRusageCPU()
	self, desc := s.readTree()
	treeMem := self.physFoot
	treeThreads := self.threads
	for _, sn := range desc {
		treeMem += sn.physFoot
		treeThreads += sn.threads
	}
	sp := &spanTracker{
		sampler:       s,
		start:         now,
		startUser:     userSec,
		startSys:      sysSec,
		startChildMax: childMax,
		startSelf:     self,
		baseDesc:      desc,
		seenDesc:      map[procKey]procSnap{},
		peakMem:       treeMem,
		peakThreads:   treeThreads,
	}
	s.mu.Lock()
	if !s.closed {
		s.active[sp] = struct{}{}
		s.ensureStarted()
	}
	s.mu.Unlock()
	return sp
}

func subSat(end, start uint64) uint64 {
	if end > start {
		return end - start
	}
	return 0
}

func (sp *spanTracker) finish(end time.Time, reportBytes int64) *work.Metrics {
	if sp == nil {
		return nil
	}
	selfEnd, _ := sp.sampler.sampleOnce()
	userEnd, sysEnd, childMaxEnd := readRusageCPU()

	sp.sampler.mu.Lock()
	delete(sp.sampler.active, sp)
	peakMem := sp.peakMem
	peakThreads := sp.peakThreads
	peakChildLifeFP := sp.peakChildLifeFP
	seen := sp.seenDesc
	sp.sampler.mu.Unlock()

	diskRead := subSat(selfEnd.diskRead, sp.startSelf.diskRead)
	diskWrite := subSat(selfEnd.diskWrite, sp.startSelf.diskWrite)
	logicalWrite := subSat(selfEnd.logicalWrite, sp.startSelf.logicalWrite)
	subprocs := 0
	for k, sn := range seen {
		if base, existed := sp.baseDesc[k]; existed {
			diskRead += subSat(sn.diskRead, base.diskRead)
			diskWrite += subSat(sn.diskWrite, base.diskWrite)
			logicalWrite += subSat(sn.logicalWrite, base.logicalWrite)
		} else {
			subprocs++
			diskRead += sn.diskRead
			diskWrite += sn.diskWrite
			logicalWrite += sn.logicalWrite
		}
	}
	if peakChildLifeFP > peakMem {
		peakMem = peakChildLifeFP
	}
	if childMaxEnd > sp.startChildMax && childMaxEnd > peakMem {
		peakMem = childMaxEnd
	}
	if selfEnd.physFoot > peakMem {
		peakMem = selfEnd.physFoot
	}
	if selfEnd.threads > peakThreads {
		peakThreads = selfEnd.threads
	}

	return &work.Metrics{
		WallSec:      round3(end.Sub(sp.start).Seconds()),
		CPUUserSec:   round3(userEnd - sp.startUser),
		CPUSysSec:    round3(sysEnd - sp.startSys),
		DiskRead:     diskRead,
		DiskWrite:    diskWrite,
		LogicalWrite: logicalWrite,
		ReportBytes:  reportBytes,
		PeakMem:      peakMem,
		PeakThreads:  peakThreads,
		Subprocesses: subprocs,
	}
}
