//go:build windows

package diskindex

import (
	"encoding/binary"
	"errors"
	"math"
	"os"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/meimingqi222/quick-cleaner/internal/platform"
)

// mappedDiskIndex keeps a v7 base mapped on Windows instead of copying every
// 24-byte record into a separate heap allocation. The mapping stays attached to
// the loaded tree and is the read buffer for its base nodes.
type mappedDiskIndex struct {
	handle  windows.Handle
	mapping windows.Handle
	addr    uintptr
	data    []byte
	cleanup runtime.Cleanup
}

type mappedIndexResources struct {
	handle  windows.Handle
	mapping windows.Handle
	addr    uintptr
}

func releaseMappedIndex(r mappedIndexResources) {
	if r.addr != 0 {
		_ = windows.UnmapViewOfFile(r.addr)
	}
	if r.mapping != 0 && r.mapping != windows.InvalidHandle {
		_ = windows.CloseHandle(r.mapping)
	}
	if r.handle != 0 && r.handle != windows.InvalidHandle {
		_ = windows.CloseHandle(r.handle)
	}
}

// mappedViewSlice converts an OS-owned MapViewOfFile base address into a byte
// slice without triggering go vet's unsafeptr check; the address lives outside
// the Go heap and never moves under GC.
func mappedViewSlice(addr uintptr, size int) []byte {
	var ptr unsafe.Pointer
	*(*uintptr)(unsafe.Pointer(&ptr)) = addr
	return unsafe.Slice((*byte)(ptr), size)
}

// mappedTreeBase is the read-only view a loaded tree keeps of its v7 file.
type mappedTreeBase struct {
	mapped         *mappedDiskIndex
	file           []byte
	entryOff       int
	uniqueSize     uint64
	sortedChildren map[uint32][]uint32
	tagNodes       []uint32
}

func newMappedSizeTree(mapped *mappedDiskIndex, file []byte, volume VolumeID, n, entryOff int) *SizeTree {
	return &SizeTree{volume: volume, base: &mappedTreeBase{mapped: mapped, file: file, entryOff: entryOff}, baseCount: n, childNames: make(map[uint32]map[string]uint32)}
}

func (b *mappedTreeBase) rememberSortedChildren(parent uint32, children []uint32) {
	if b.sortedChildren == nil {
		b.sortedChildren = make(map[uint32][]uint32)
	}
	b.sortedChildren[parent] = children
}
func (b *mappedTreeBase) setUniqueFileSize(size uint64) { b.uniqueSize = size }
func (b *mappedTreeBase) uniqueFileSize() uint64        { return b.uniqueSize }
func (b *mappedTreeBase) rememberCacheTag(idx uint32)   { b.tagNodes = append(b.tagNodes, idx) }
func (b *mappedTreeBase) cacheTagNodes() []uint32       { return b.tagNodes }
func (b *mappedTreeBase) children(parent uint32) treeChildView {
	if b.sortedChildren != nil {
		if children, ok := b.sortedChildren[parent]; ok {
			return treeChildView{slots: children}
		}
	}
	cs, ca := int(cacheU32(b.file, 88)), int(cacheU32(b.file, 92))
	start, stop := int(cacheU32(b.file, cs+int(parent)*4)), int(cacheU32(b.file, cs+(int(parent)+1)*4))
	return treeChildView{data: b.file[ca+start*4 : ca+stop*4], owner: b.mapped}
}

func (b *mappedTreeBase) values(idx uint32) treeSlot {
	raw := b.file[b.entryOff+int(idx)*24:][:24]
	bits := cacheU32(raw, 0)
	slot := treeSlot{TreeIndexEntry: TreeIndexEntry{Parent: bits & cacheParentMask, Used: bits&cacheUsedBit != 0, IsDir: bits&cacheDirBit != 0, Size: cacheU64(raw, 8), Mtime: uint64(cacheU32(raw, 16))}, files: uint64(cacheU32(raw, 20))}
	runtime.KeepAlive(b.mapped)
	return slot
}
func (b *mappedTreeBase) name(idx uint32) string {
	defer runtime.KeepAlive(b.mapped)
	pool := b.pool()
	off := int(b.nameOff(idx))
	n := int(binary.LittleEndian.Uint16(pool[off:]))
	return string(pool[off+2 : off+2+n])
}

// withNameBytes passes the node's raw UTF-8 name bytes to fn without allocating
// a Go string. The slice must not escape fn.
func (b *mappedTreeBase) withNameBytes(idx uint32, fn func([]byte)) {
	defer runtime.KeepAlive(b.mapped)
	pool := b.pool()
	off := int(b.nameOff(idx))
	n := int(binary.LittleEndian.Uint16(pool[off:]))
	fn(pool[off+2 : off+2+n])
}
func (b *mappedTreeBase) slot(idx uint32) treeSlot {
	slot := b.values(idx)
	slot.Name = b.name(idx)
	return slot
}

// Header callers may outlive their tree. Copy these few bytes so no raw mapped
// slice can survive without keeping the mapping owner reachable.
func (b *mappedTreeBase) header() []byte {
	header := make([]byte, 128)
	copy(header, b.file[:128])
	runtime.KeepAlive(b.mapped)
	return header
}

// bits and nameOff read one record's packed parent/flags word and name-pool
// offset without decoding its name.
func (b *mappedTreeBase) bits(idx uint32) uint32 {
	bits := cacheU32(b.file, b.entryOff+int(idx)*24)
	runtime.KeepAlive(b.mapped)
	return bits
}
func (b *mappedTreeBase) nameOff(idx uint32) uint32 {
	off := cacheU32(b.file, b.entryOff+int(idx)*24+4)
	runtime.KeepAlive(b.mapped)
	return off
}

func (b *mappedTreeBase) nameEqualFold(idx uint32, want string) bool {
	defer runtime.KeepAlive(b.mapped)
	pool := b.pool()
	off := uint64(b.nameOff(idx))
	prefix, err := cacheRange(pool, off, 2)
	if err != nil {
		return false
	}
	n := uint64(binary.LittleEndian.Uint16(prefix))
	if n != uint64(len(want)) {
		return false
	}
	name, err := cacheRange(pool, off+2, n)
	return err == nil && asciiEqFold(string(name), want)
}

// matchName passes the node's raw UTF-8 name bytes to match without allocating
// a Go string. The slice must not escape match.
func (b *mappedTreeBase) matchName(idx uint32, match func([]byte) bool) bool {
	defer runtime.KeepAlive(b.mapped)
	pool := b.pool()
	off := uint64(b.nameOff(idx))
	prefix, err := cacheRange(pool, off, 2)
	if err != nil {
		return false
	}
	n := uint64(binary.LittleEndian.Uint16(prefix))
	name, err := cacheRange(pool, off+2, n)
	if err != nil {
		return false
	}
	return match(name)
}

// matchingNameOffsets scans the deduplicated v7 name pool zero-copy and returns
// the set of matching pool offsets (or nil when none match).
func (b *mappedTreeBase) matchingNameOffsets(match func([]byte) bool) map[uint32]struct{} {
	defer runtime.KeepAlive(b.mapped)
	pool := b.pool()
	var matched map[uint32]struct{}
	for off := 0; off+2 <= len(pool); {
		n := int(binary.LittleEndian.Uint16(pool[off:]))
		if n > len(pool)-off-2 {
			break
		}
		end := off + 2 + n
		if match(pool[off+2 : end]) {
			if matched == nil {
				matched = make(map[uint32]struct{})
			}
			matched[uint32(off)] = struct{}{}
		}
		off = end
	}
	return matched
}

func (b *mappedTreeBase) pool() []byte {
	off, n := int(cacheU32(b.file, 80)), int(cacheU32(b.file, 16))
	if off < 0 || n < 0 || off+n > len(b.file) {
		return nil
	}
	return b.file[off : off+n]
}

func (b *mappedTreeBase) poolLen() int {
	n := int(cacheU32(b.file, 16))
	runtime.KeepAlive(b.mapped)
	return n
}

func (b *mappedTreeBase) usedCount(directory bool) uint64 {
	off := 32
	if directory {
		off = 40
	}
	n := cacheU64(b.file, off)
	runtime.KeepAlive(b.mapped)
	return n
}

func mapDiskIndex(path string) (*mappedDiskIndex, error) {
	before, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || platform.DevEnvStorageIsReparse(before) {
		return nil, cacheInvalid("cache path is not a regular file")
	}
	pathPtr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	// FILE_SHARE_DELETE lets publishDiskIndex rename a mapped base file aside on
	// Windows while existing readers continue reading their mapped view safely.
	// FILE_FLAG_OPEN_REPARSE_POINT prevents following a link swapped in after Lstat.
	handle, err := windows.CreateFile(
		pathPtr,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return nil, err
	}
	var fi windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &fi); err != nil {
		_ = windows.CloseHandle(handle)
		return nil, err
	}
	if fi.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) != 0 {
		_ = windows.CloseHandle(handle)
		return nil, cacheInvalid("cache path is not a regular file")
	}
	size := int64(fi.FileSizeHigh)<<32 | int64(fi.FileSizeLow)
	if size < 128 {
		_ = windows.CloseHandle(handle)
		return nil, cacheInvalid("unknown or incomplete base")
	}
	if uint64(size) > uint64(math.MaxInt) {
		_ = windows.CloseHandle(handle)
		return nil, cacheInvalid("base exceeds address space")
	}
	mapping, err := windows.CreateFileMapping(handle, nil, windows.PAGE_READONLY, 0, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(handle)
		return nil, err
	}
	addr, err := windows.MapViewOfFile(mapping, windows.FILE_MAP_READ, 0, 0, uintptr(size))
	if err != nil {
		_ = windows.CloseHandle(mapping)
		_ = windows.CloseHandle(handle)
		return nil, err
	}
	data := mappedViewSlice(addr, int(size))
	mapped := &mappedDiskIndex{
		handle:  handle,
		mapping: mapping,
		addr:    addr,
		data:    data,
	}
	// The cleanup argument must not point back to mapped, or it would keep
	// its own owner reachable forever. Borrowed spill wrappers have no cleanup.
	mapped.cleanup = runtime.AddCleanup(mapped, releaseMappedIndex, mappedIndexResources{
		handle:  handle,
		mapping: mapping,
		addr:    addr,
	})
	return mapped, nil
}

// mapSpillOutput maps a freshly truncated file for the streaming v7 build.
// Writing into the mapping is the point: the name pool never exists twice.
func mapSpillOutput(file *os.File, size int) ([]byte, error) {
	if size <= 0 {
		return nil, cacheInvalid("invalid spill mapping size")
	}
	if err := file.Truncate(int64(size)); err != nil {
		return nil, err
	}
	mapping, err := windows.CreateFileMapping(windows.Handle(file.Fd()), nil, windows.PAGE_READWRITE, 0, 0, nil)
	if err != nil {
		return nil, err
	}
	addr, err := windows.MapViewOfFile(mapping, windows.FILE_MAP_READ|windows.FILE_MAP_WRITE, 0, 0, uintptr(size))
	_ = windows.CloseHandle(mapping)
	if err != nil {
		return nil, err
	}
	return mappedViewSlice(addr, size), nil
}

func unmapSpillOutput(buf []byte) {
	if len(buf) > 0 {
		_ = windows.UnmapViewOfFile(uintptr(unsafe.Pointer(&buf[0])))
	}
}

// releasePages is a no-op on Windows: clean read-only file-backed pages are
// already reclaimable by the OS standby list without discarding backing data.
func (m *mappedDiskIndex) releasePages() {
	runtime.KeepAlive(m)
}

func (m *mappedDiskIndex) close() {
	if m == nil {
		return
	}
	m.cleanup.Stop()
	if m.addr != 0 {
		_ = windows.UnmapViewOfFile(m.addr)
		m.addr = 0
	}
	m.data = nil
	if m.mapping != 0 && m.mapping != windows.InvalidHandle {
		_ = windows.CloseHandle(m.mapping)
		m.mapping = 0
	}
	if m.handle != 0 && m.handle != windows.InvalidHandle {
		_ = windows.CloseHandle(m.handle)
		m.handle = 0
	}
	runtime.KeepAlive(m)
}

func (m *mappedDiskIndex) bytes() []byte {
	if m == nil {
		return nil
	}
	return m.data
}

// The builder owns this writable mapping and unmaps it before publication;
// no SizeTree returned from this validation may escape that scope.
func decodeSpillIndex(index []byte, volume VolumeID) (*decodedDiskIndex, error) {
	return decodeDiskIndexWithMapping(index, volume, &mappedDiskIndex{data: index})
}

func isMappedFileBusyErr(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_ACCESS_DENIED) ||
		errors.Is(err, windows.ERROR_USER_MAPPED_FILE) ||
		errors.Is(err, os.ErrPermission)
}
