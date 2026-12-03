//go:build darwin

package platform

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

const (
	darwinPosixSpawnSetPGroup      uint16 = 0x0002
	darwinPosixSpawnSetSigDef      uint16 = 0x0004
	darwinPosixSpawnSetSigMask     uint16 = 0x0008
	darwinPosixSpawnCloexecDefault uint16 = 0x4000
	darwinTaskVMInfoFlavor         int32  = 22
	darwinTaskVMInfoRev1WordCount  uint32 = 38
)

var darwinDevNull = []byte("/dev/null\x00")

var darwinSpawnSystem struct {
	sync.Once
	err             error
	spawn           func(pid *int32, path *byte, actions *uintptr, attr *uintptr, argv **byte, envp **byte) int32
	attrInit        func(attr *uintptr) int32
	attrDestroy     func(attr *uintptr) int32
	attrSetFlags    func(attr *uintptr, flags uint16) int32
	attrSetPGroup   func(attr *uintptr, pgroup int32) int32
	attrSetSigMask  func(attr *uintptr, sigmask *uint32) int32
	attrSetSigDef   func(attr *uintptr, sigdef *uint32) int32
	actionsInit     func(actions *uintptr) int32
	actionsDestroy  func(actions *uintptr) int32
	actionsAddDup2  func(actions *uintptr, fd int32, newfd int32) int32
	actionsAddOpen  func(actions *uintptr, fd int32, path *byte, oflag int32, mode uint32) int32
	actionsAddChdir func(actions *uintptr, path *byte) int32
	machTaskSelf    func() uint32
	taskInfo        func(targetTask uint32, flavor int32, out unsafe.Pointer, count *uint32) int32
}

func loadDarwinSpawnSystem() error {
	darwinSpawnSystem.Do(func() {
		var handle uintptr
		handle, darwinSpawnSystem.err = purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_LOCAL)
		if darwinSpawnSystem.err != nil {
			return
		}
		for _, binding := range []struct {
			name string
			fn   any
		}{
			{"posix_spawn", &darwinSpawnSystem.spawn},
			{"posix_spawnattr_init", &darwinSpawnSystem.attrInit},
			{"posix_spawnattr_destroy", &darwinSpawnSystem.attrDestroy},
			{"posix_spawnattr_setflags", &darwinSpawnSystem.attrSetFlags},
			{"posix_spawnattr_setpgroup", &darwinSpawnSystem.attrSetPGroup},
			{"posix_spawnattr_setsigmask", &darwinSpawnSystem.attrSetSigMask},
			{"posix_spawnattr_setsigdefault", &darwinSpawnSystem.attrSetSigDef},
			{"posix_spawn_file_actions_init", &darwinSpawnSystem.actionsInit},
			{"posix_spawn_file_actions_destroy", &darwinSpawnSystem.actionsDestroy},
			{"posix_spawn_file_actions_adddup2", &darwinSpawnSystem.actionsAddDup2},
			{"posix_spawn_file_actions_addopen", &darwinSpawnSystem.actionsAddOpen},
			{"mach_task_self", &darwinSpawnSystem.machTaskSelf},
			{"task_info", &darwinSpawnSystem.taskInfo},
		} {
			address, err := purego.Dlsym(handle, binding.name)
			if err != nil {
				darwinSpawnSystem.err = err
				return
			}
			purego.RegisterFunc(binding.fn, address)
		}
		// Prefer POSIX.1-2024 posix_spawn_file_actions_addchdir (macOS 26+)
		// and fall back to posix_spawn_file_actions_addchdir_np (macOS 10.15+).
		addr, err := purego.Dlsym(handle, "posix_spawn_file_actions_addchdir")
		if err != nil {
			addr, err = purego.Dlsym(handle, "posix_spawn_file_actions_addchdir_np")
		}
		if err != nil {
			darwinSpawnSystem.err = err
			return
		}
		purego.RegisterFunc(&darwinSpawnSystem.actionsAddChdir, addr)
	})
	return darwinSpawnSystem.err
}

func darwinCStringArray(items []string) ([]*byte, [][]byte, error) {
	ptrs := make([]*byte, len(items)+1)
	bufs := make([][]byte, len(items))
	for i, s := range items {
		b, err := unix.ByteSliceFromString(s)
		if err != nil {
			return nil, nil, err
		}
		bufs[i] = b
		ptrs[i] = &b[0]
	}
	return ptrs, bufs, nil
}

// startCommandTree launches children via posix_spawn (through purego, keeping
// CGO_ENABLED=0 builds working) instead of Go's fork+execve. Forking marks
// dirty Go heap arenas SM=COW in XNU, which causes subsequent
// MADV_FREE_REUSABLE calls from debug.FreeOSMemory to stop reducing Physical
// footprint for the rest of the process lifetime.
func startCommandTree(cmd *exec.Cmd) (*startedCommandTree, error) {
	if cmd.Err != nil {
		return nil, cmd.Err
	}
	outFile, outOK := cmd.Stdout.(*os.File)
	errFile, errOK := cmd.Stderr.(*os.File)
	if !outOK || !errOK || len(cmd.ExtraFiles) > 0 {
		return startExecCommandTreeFallback(cmd)
	}
	if err := loadDarwinSpawnSystem(); err != nil {
		return startExecCommandTreeFallback(cmd)
	}
	path := cmd.Path
	if path == "" {
		return nil, errors.New("exec: no command")
	}
	if !strings.ContainsRune(path, '/') {
		resolved, err := exec.LookPath(path)
		if err != nil {
			return nil, err
		}
		path = resolved
	}
	args := cmd.Args
	if len(args) == 0 {
		args = []string{path}
	}
	env := cmd.Environ()

	pathBuf, err := unix.ByteSliceFromString(path)
	if err != nil {
		return nil, err
	}
	var dirBuf []byte
	if cmd.Dir != "" {
		dirBuf, err = unix.ByteSliceFromString(cmd.Dir)
		if err != nil {
			return nil, err
		}
	}
	argvPtrs, argvBufs, err := darwinCStringArray(args)
	if err != nil {
		return nil, err
	}
	envpPtrs, envpBufs, err := darwinCStringArray(env)
	if err != nil {
		return nil, err
	}

	stdinFD := -1
	var stdinFile *os.File
	var stdinPipeR, stdinPipeW *os.File
	if cmd.Stdin != nil {
		if f, ok := cmd.Stdin.(*os.File); ok {
			stdinFile = f
			stdinFD = int(f.Fd())
		} else {
			r, w, err := os.Pipe()
			if err != nil {
				return nil, err
			}
			stdinPipeR, stdinPipeW = r, w
			stdinFD = int(r.Fd())
		}
	}
	if stdinPipeR != nil {
		defer stdinPipeR.Close()
	}

	var cleanups []func()
	runCleanups := func() {
		for _, fn := range cleanups {
			fn()
		}
	}
	dupSafe := func(fd int) (int, error) {
		if fd < 0 || fd >= 3 {
			return fd, nil
		}
		nfd, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 3)
		if err != nil {
			return -1, err
		}
		cleanups = append(cleanups, func() { _ = syscall.Close(nfd) })
		return nfd, nil
	}
	safeIn, err := dupSafe(stdinFD)
	if err != nil {
		runCleanups()
		if stdinPipeW != nil {
			_ = stdinPipeW.Close()
		}
		return nil, err
	}
	safeOut, err := dupSafe(int(outFile.Fd()))
	if err != nil {
		runCleanups()
		if stdinPipeW != nil {
			_ = stdinPipeW.Close()
		}
		return nil, err
	}
	safeErr, err := dupSafe(int(errFile.Fd()))
	if err != nil {
		runCleanups()
		if stdinPipeW != nil {
			_ = stdinPipeW.Close()
		}
		return nil, err
	}

	var attr uintptr
	rc := darwinSpawnSystem.attrInit(&attr)
	if rc != 0 {
		runCleanups()
		if stdinPipeW != nil {
			_ = stdinPipeW.Close()
		}
		return nil, syscall.Errno(rc)
	}
	defer darwinSpawnSystem.attrDestroy(&attr)

	flags := darwinPosixSpawnSetPGroup |
		darwinPosixSpawnCloexecDefault |
		darwinPosixSpawnSetSigDef |
		darwinPosixSpawnSetSigMask
	rc = darwinSpawnSystem.attrSetFlags(&attr, flags)
	if rc == 0 {
		rc = darwinSpawnSystem.attrSetPGroup(&attr, 0)
	}
	var emptySig uint32
	allSig := ^uint32(0)
	if rc == 0 {
		rc = darwinSpawnSystem.attrSetSigMask(&attr, &emptySig)
	}
	if rc == 0 {
		rc = darwinSpawnSystem.attrSetSigDef(&attr, &allSig)
	}
	if rc != 0 {
		runCleanups()
		if stdinPipeW != nil {
			_ = stdinPipeW.Close()
		}
		return nil, syscall.Errno(rc)
	}

	var actions uintptr
	rc = darwinSpawnSystem.actionsInit(&actions)
	if rc != 0 {
		runCleanups()
		if stdinPipeW != nil {
			_ = stdinPipeW.Close()
		}
		return nil, syscall.Errno(rc)
	}
	defer darwinSpawnSystem.actionsDestroy(&actions)

	if len(dirBuf) > 0 {
		rc = darwinSpawnSystem.actionsAddChdir(&actions, &dirBuf[0])
	}
	if rc == 0 {
		if safeIn >= 0 {
			rc = darwinSpawnSystem.actionsAddDup2(&actions, int32(safeIn), 0)
		} else {
			rc = darwinSpawnSystem.actionsAddOpen(&actions, 0, &darwinDevNull[0], syscall.O_RDONLY, 0)
		}
	}
	if rc == 0 {
		rc = darwinSpawnSystem.actionsAddDup2(&actions, int32(safeOut), 1)
	}
	if rc == 0 {
		rc = darwinSpawnSystem.actionsAddDup2(&actions, int32(safeErr), 2)
	}
	var childPID int32
	if rc == 0 {
		rc = darwinSpawnSystem.spawn(&childPID, &pathBuf[0], &actions, &attr, &argvPtrs[0], &envpPtrs[0])
	}

	runtime.KeepAlive(pathBuf)
	runtime.KeepAlive(dirBuf)
	runtime.KeepAlive(argvPtrs)
	runtime.KeepAlive(argvBufs)
	runtime.KeepAlive(envpPtrs)
	runtime.KeepAlive(envpBufs)
	runtime.KeepAlive(stdinFile)
	runtime.KeepAlive(stdinPipeR)
	runtime.KeepAlive(outFile)
	runtime.KeepAlive(errFile)
	runCleanups()
	if rc != 0 {
		if stdinPipeW != nil {
			_ = stdinPipeW.Close()
		}
		return nil, syscall.Errno(rc)
	}

	pid := int(childPID)
	var stdinCloseOnce sync.Once
	closeStdin := func() {
		stdinCloseOnce.Do(func() {
			if stdinPipeW != nil {
				_ = stdinPipeW.Close()
			}
		})
	}
	var stdinDone chan struct{}
	if stdinPipeW != nil {
		stdinDone = make(chan struct{})
		reader := cmd.Stdin
		go func() {
			defer close(stdinDone)
			_, _ = io.Copy(stdinPipeW, reader)
			closeStdin()
		}()
	}

	var killOnce sync.Once
	return &startedCommandTree{
		kill: func() {
			killOnce.Do(func() {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
				closeStdin()
			})
		},
		wait: func() (*int, bool, error) {
			var ws syscall.WaitStatus
			for {
				_, err := syscall.Wait4(pid, &ws, 0, nil)
				if err == syscall.EINTR {
					continue
				}
				closeStdin()
				if stdinDone != nil {
					<-stdinDone
				}
				if err != nil {
					return nil, false, err
				}
				if ws.Exited() {
					code := ws.ExitStatus()
					return &code, code == 0, nil
				}
				return nil, false, nil
			}
		},
	}, nil
}

// task_vm_info rev1 layout (TASK_VM_INFO_REV1_COUNT = 38 natural_t words).
type darwinTaskVMInfoRev1 struct {
	VirtualSize               uint64
	RegionCount               int32
	PageSize                  int32
	ResidentSize              uint64
	ResidentSizePeak          uint64
	Device                    uint64
	DevicePeak                uint64
	Internal                  uint64
	InternalPeak              uint64
	External                  uint64
	ExternalPeak              uint64
	Reusable                  uint64
	ReusablePeak              uint64
	PurgeableVolatilePmap     uint64
	PurgeableVolatileResident uint64
	PurgeableVolatileVirtual  uint64
	Compressed                uint64
	CompressedPeak            uint64
	CompressedLifetime        uint64
	PhysFootprint             uint64
}

func processPhysFootprint() (uint64, bool) {
	if err := loadDarwinSpawnSystem(); err != nil {
		return 0, false
	}
	var info darwinTaskVMInfoRev1
	count := uint32(unsafe.Sizeof(info) / 4)
	if count != darwinTaskVMInfoRev1WordCount {
		return 0, false
	}
	if kr := darwinSpawnSystem.taskInfo(darwinSpawnSystem.machTaskSelf(), darwinTaskVMInfoFlavor, unsafe.Pointer(&info), &count); kr != 0 {
		return 0, false
	}
	return info.PhysFootprint, true
}

func startExecCommandTreeFallback(cmd *exec.Cmd) (*startedCommandTree, error) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.SysProcAttr.Pgid = 0
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	var once sync.Once
	return &startedCommandTree{
		kill: func() { once.Do(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }) },
		wait: func() (*int, bool, error) { return waitExecCommand(cmd) },
	}, nil
}
