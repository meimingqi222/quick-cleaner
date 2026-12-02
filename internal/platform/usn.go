package platform

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf16"
)

var (
	// ErrUSNUnavailable signals that the USN journal cannot be queried or read on
	// this volume or platform (e.g. non-NTFS, insufficient privilege, or
	// non-Windows OS).
	ErrUSNUnavailable = errors.New("usn journal unavailable")
	// ErrUSNJournalInactive signals an NTFS volume whose USN change journal is
	// not active or is being deleted; full MFT scanning remains possible without
	// persisting a replayable journal watermark.
	ErrUSNJournalInactive = errors.New("usn journal inactive")
	// ErrUSNMalformed signals a truncated or invalid USN journal buffer/record.
	ErrUSNMalformed = errors.New("malformed usn journal record")

	errUSNHandleEOF           = errors.New("usn handle eof")
	errUSNJournalEntryDeleted = errors.New("usn journal entry deleted")
	errUSNMissingParent       = errors.New("missing parent lineage")
	errUSNParentCycle         = errors.New("parent lineage cycle")
	errUSNParentDepth         = errors.New("parent lineage depth exceeded")
	errUSNOutsideVolume       = errors.New("path outside volume")
)

// Win32 USN reason bitmask constants (winioctl.h).
const (
	USNReasonDataOverwrite       uint32 = 0x00000001
	USNReasonDataExtend          uint32 = 0x00000002
	USNReasonDataTruncation      uint32 = 0x00000004
	USNReasonNamedDataOverwrite  uint32 = 0x00000010
	USNReasonNamedDataExtend     uint32 = 0x00000020
	USNReasonNamedDataTruncation uint32 = 0x00000040
	USNReasonFileCreate          uint32 = 0x00000100
	USNReasonFileDelete          uint32 = 0x00000200
	USNReasonEAChange            uint32 = 0x00000400
	USNReasonSecurityChange      uint32 = 0x00000800
	USNReasonRenameOldName       uint32 = 0x00001000
	USNReasonRenameNewName       uint32 = 0x00002000
	USNReasonIndexableChange     uint32 = 0x00004000
	USNReasonBasicInfoChange     uint32 = 0x00008000
	USNReasonHardLinkChange      uint32 = 0x00010000
	USNReasonCompressionChange   uint32 = 0x00020000
	USNReasonEncryptionChange    uint32 = 0x00040000
	USNReasonObjectIDChange      uint32 = 0x00080000
	USNReasonReparsePointChange  uint32 = 0x00100000
	USNReasonStreamChange        uint32 = 0x00200000
	USNReasonTransactedChange    uint32 = 0x00400000
	USNReasonIntegrityChange     uint32 = 0x00800000
	USNReasonClose               uint32 = 0x80000000
)

const (
	usnFileAttrDirectory    uint32 = 0x00000010
	usnFileAttrReparsePoint uint32 = 0x00000400

	usnRecordV2MinSize = 60
	usnRecordV3MinSize = 76
	usnMaxParentDepth  = 256
)

const (
	usnFileRelevantMask = USNReasonDataOverwrite |
		USNReasonDataExtend |
		USNReasonDataTruncation |
		USNReasonFileCreate |
		USNReasonFileDelete |
		USNReasonRenameOldName |
		USNReasonRenameNewName |
		USNReasonBasicInfoChange |
		USNReasonHardLinkChange |
		USNReasonReparsePointChange

	usnDirRescanMask = USNReasonFileCreate |
		USNReasonRenameNewName |
		USNReasonReparsePointChange |
		USNReasonHardLinkChange

	usnDirRemoveMask = USNReasonFileDelete |
		USNReasonRenameOldName
)

// USNJournalInfo describes the active NTFS USN journal bounds for one volume.
type USNJournalInfo struct {
	JournalID      uint64
	FirstUSN       int64
	NextUSN        int64
	LowestValidUSN int64
	MaxUSN         int64
}

// USNRecord is a decoded USN_RECORD_V2 or USN_RECORD_V3 entry.
type USNRecord struct {
	USN            int64
	FileRef        uint64
	ParentFileRef  uint64
	Reason         uint32
	FileAttributes uint32
	Name           string
}

// USNChanges is the reduced incremental change set produced from a USN batch.
type USNChanges struct {
	Paths, MustRescan []string
	// SecurityChanged carries directories that saw USNReasonSecurityChange so
	// callers can rescan previously unreadable/blocked subtrees whose ACLs were
	// restored without rescanning healthy directories.
	SecurityChanged []string
	// HardLinkChanged reports that at least one non-metadata entry observed
	// USNReasonHardLinkChange and cannot be reconciled by single-path updates.
	HardLinkChanged  bool
	JournalID        uint64
	NextUSN          int64
	RequiresFullScan bool
	FullScanReason   string
	RawEventCount    int
	Incomplete       bool
}

// ParseUSNRecords parses the output buffer returned by FSCTL_READ_USN_JOURNAL.
// The first 8 bytes carry the next USN (little-endian int64), followed by packed
// USN_RECORD_V2 or USN_RECORD_V3 records. Malformed, truncated, zero-length, or
// 128-bit V3 records with non-zero high 64 bits fail closed with ErrUSNMalformed.
func ParseUSNRecords(buf []byte) (int64, []USNRecord, error) {
	nextUSN, _, records, err := parseUSNRecordsFiltered(buf, false)
	if err != nil {
		return 0, nil, err
	}
	return nextUSN, records, nil
}

func isUSNNoiseFileRecord(fileAttributes, reason uint32) bool {
	return fileAttributes&usnFileAttrDirectory == 0 && reason&usnFileRelevantMask == 0
}

func parseUSNRecordsFiltered(buf []byte, skipNoiseFiles bool) (int64, int, []USNRecord, error) {
	if len(buf) < 8 {
		return 0, 0, nil, ErrUSNMalformed
	}
	le := binary.LittleEndian
	nextUSN := int64(le.Uint64(buf[:8]))
	p := buf[8:]
	var records []USNRecord
	rawCount := 0
	for len(p) > 0 {
		if len(p) < 8 {
			return 0, 0, nil, ErrUSNMalformed
		}
		recLenU := le.Uint32(p[0:4])
		if recLenU == 0 || uint64(recLenU) > uint64(len(p)) {
			return 0, 0, nil, ErrUSNMalformed
		}
		recLen := int(recLenU)
		major := le.Uint16(p[4:6])
		recBuf := p[:recLen]
		var rec USNRecord
		var nameLen, nameOff int
		switch major {
		case 2:
			if recLen < usnRecordV2MinSize {
				return 0, 0, nil, ErrUSNMalformed
			}
			rec.FileRef = le.Uint64(recBuf[8:16])
			rec.ParentFileRef = le.Uint64(recBuf[16:24])
			rec.USN = int64(le.Uint64(recBuf[24:32]))
			rec.Reason = le.Uint32(recBuf[40:44])
			rec.FileAttributes = le.Uint32(recBuf[52:56])
			nameLen = int(le.Uint16(recBuf[56:58]))
			nameOff = int(le.Uint16(recBuf[58:60]))
			if nameOff < usnRecordV2MinSize {
				return 0, 0, nil, ErrUSNMalformed
			}
		case 3:
			if recLen < usnRecordV3MinSize {
				return 0, 0, nil, ErrUSNMalformed
			}
			// Fail closed if the 128-bit reference exceeds 64-bit NTFS FRNs.
			if le.Uint64(recBuf[16:24]) != 0 || le.Uint64(recBuf[32:40]) != 0 {
				return 0, 0, nil, ErrUSNMalformed
			}
			rec.FileRef = le.Uint64(recBuf[8:16])
			rec.ParentFileRef = le.Uint64(recBuf[24:32])
			rec.USN = int64(le.Uint64(recBuf[40:48]))
			rec.Reason = le.Uint32(recBuf[56:60])
			rec.FileAttributes = le.Uint32(recBuf[68:72])
			nameLen = int(le.Uint16(recBuf[72:74]))
			nameOff = int(le.Uint16(recBuf[74:76]))
			if nameOff < usnRecordV3MinSize {
				return 0, 0, nil, ErrUSNMalformed
			}
		default:
			return 0, 0, nil, ErrUSNMalformed
		}
		if nameLen%2 != 0 || nameOff > recLen || nameLen > recLen-nameOff {
			return 0, 0, nil, ErrUSNMalformed
		}
		nameBytes := recBuf[nameOff : nameOff+nameLen]
		rawCount++
		if skipNoiseFiles && isUSNNoiseFileRecord(rec.FileAttributes, rec.Reason) {
			if !validUSNUTF16LE(nameBytes) {
				return 0, 0, nil, ErrUSNMalformed
			}
			p = p[recLen:]
			continue
		}
		name, ok := decodeUSNUTF16LE(nameBytes)
		if !ok {
			return 0, 0, nil, ErrUSNMalformed
		}
		if skipNoiseFiles && isUSNRootFRN(rec.ParentFileRef) && isUSNRootMetadataName(name) {
			p = p[recLen:]
			continue
		}
		rec.Name = name
		records = append(records, rec)
		p = p[recLen:]
	}
	return nextUSN, rawCount, records, nil
}

type usnReadLoopResult struct {
	records        []USNRecord
	deliveredUSN   int64
	incomplete     bool
	fullScanReason string
	rawCount       int
}

type usnDedupKey struct {
	fileRef       uint64
	parentFileRef uint64
	name          string
}

// readUSNLoop advances strictly by delivered USN progress, failing closed on
// truncated (<8 byte) replies and marking Incomplete instead of jumping past
// unread [deliveredUSN, info.NextUSN) history when the stream stops early.
// Pure noise file records and root NTFS metadata do not consume maxRecords, and
// repeated writes to the same (FileRef, ParentFileRef, Name) coalesce in place
// while preserving the union of Reason flags and latest USN sequence.
func readUSNLoop(
	ctx context.Context,
	info USNJournalInfo,
	sinceUSN int64,
	maxRecords int,
	readChunk func(startUSN int64) ([]byte, error),
) (usnReadLoopResult, error) {
	curUSN := sinceUSN
	targetUSN := info.NextUSN
	var allRecords []USNRecord
	seen := make(map[usnDedupKey]int)
	totalRaw := 0

	for curUSN < targetUSN {
		if err := ctx.Err(); err != nil {
			return usnReadLoopResult{}, err
		}
		chunk, err := readChunk(curUSN)
		if err != nil {
			if errors.Is(err, errUSNHandleEOF) {
				break
			}
			if errors.Is(err, errUSNJournalEntryDeleted) {
				return usnReadLoopResult{
					deliveredUSN:   curUSN,
					fullScanReason: "JournalWrapped",
					rawCount:       totalRaw,
				}, nil
			}
			return usnReadLoopResult{}, err
		}
		if len(chunk) < 8 {
			return usnReadLoopResult{}, ErrUSNMalformed
		}
		nextUSN, batchRaw, batch, err := parseUSNRecordsFiltered(chunk, true)
		if err != nil {
			return usnReadLoopResult{}, err
		}
		totalRaw += batchRaw
		for _, rec := range batch {
			if rec.FileRef != 0 {
				key := usnDedupKey{
					fileRef:       rec.FileRef,
					parentFileRef: rec.ParentFileRef,
					name:          rec.Name,
				}
				if pos, ok := seen[key]; ok {
					allRecords[pos].Reason |= rec.Reason
					allRecords[pos].FileAttributes |= rec.FileAttributes
					if rec.USN > allRecords[pos].USN {
						allRecords[pos].USN = rec.USN
					}
					continue
				}
				if len(allRecords)+1 > maxRecords {
					return usnReadLoopResult{
						deliveredUSN:   curUSN,
						fullScanReason: "TooManyUSNRecords",
						rawCount:       totalRaw,
					}, nil
				}
				seen[key] = len(allRecords)
				allRecords = append(allRecords, rec)
				continue
			}
			if len(allRecords)+1 > maxRecords {
				return usnReadLoopResult{
					deliveredUSN:   curUSN,
					fullScanReason: "TooManyUSNRecords",
					rawCount:       totalRaw,
				}, nil
			}
			allRecords = append(allRecords, rec)
		}
		progressed := nextUSN > curUSN
		if progressed {
			curUSN = nextUSN
		}
		if batchRaw == 0 || !progressed {
			break
		}
	}

	return usnReadLoopResult{
		records:      allRecords,
		deliveredUSN: curUSN,
		incomplete:   curUSN < targetUSN,
		rawCount:     totalRaw,
	}, nil
}

func validUSNUTF16LE(raw []byte) bool {
	if len(raw)%2 != 0 {
		return false
	}
	for i := 0; i < len(raw); i += 2 {
		if raw[i] == 0 && raw[i+1] == 0 {
			return false
		}
	}
	return true
}

func decodeUSNUTF16LE(raw []byte) (string, bool) {
	if len(raw) == 0 {
		return "", true
	}
	if len(raw)%2 != 0 {
		return "", false
	}
	units := make([]uint16, len(raw)/2)
	for i := range units {
		u := uint16(raw[i*2]) | uint16(raw[i*2+1])<<8
		if u == 0 {
			return "", false
		}
		units[i] = u
	}
	return string(utf16.Decode(units)), true
}

type usnLocalNode struct {
	parentFileRef uint64
	name          string
	isDir         bool
}

// ReduceUSNRecords validates journal continuity, resolves FRN parent chains
// (including deleted subtrees via batch-local lineage), filters NTFS metadata
// and cacheDir noise, and classifies changed paths into Paths and MustRescan.
func ReduceUSNRecords(
	mount, cacheDir string,
	sinceJournalID uint64,
	sinceUSN int64,
	info USNJournalInfo,
	records []USNRecord,
	resolvePath func(frn uint64) (string, error),
) *USNChanges {
	res := &USNChanges{
		JournalID:     info.JournalID,
		NextUSN:       info.NextUSN,
		RawEventCount: len(records),
	}
	if info.JournalID == 0 || info.JournalID != sinceJournalID {
		res.RequiresFullScan = true
		res.FullScanReason = "JournalIdChanged"
		return res
	}
	if sinceUSN < info.LowestValidUSN || sinceUSN < info.FirstUSN || sinceUSN > info.NextUSN {
		res.RequiresFullScan = true
		res.FullScanReason = "JournalWrapped"
		return res
	}
	normMount := usnNormalizeMount(mount)
	normCache := ""
	if cacheDir != "" {
		normCache = usnNormalizePath(cacheDir)
	}

	// Build local FRN lineage maps (earliest + latest observed parent+name) and
	// aggregate per-FileRef reasons so deleted/renamed subtrees resolve and
	// ephemeral create+delete ghosts never trigger false UnresolvedFRN fallbacks.
	localNodes := make(map[uint64]usnLocalNode, len(records))
	latestNodes := make(map[uint64]usnLocalNode)
	refReasons := make(map[uint64]uint32, len(records))
	for _, rec := range records {
		if rec.FileRef != 0 {
			refReasons[rec.FileRef] |= rec.Reason
		}
		if rec.FileRef == 0 || !usnValidName(rec.Name) {
			continue
		}
		node := usnLocalNode{
			parentFileRef: rec.ParentFileRef,
			name:          rec.Name,
			isDir:         rec.FileAttributes&usnFileAttrDirectory != 0,
		}
		if existing, exists := localNodes[rec.FileRef]; !exists || existing.name == "" {
			localNodes[rec.FileRef] = node
		} else if existing.parentFileRef != node.parentFileRef || existing.name != node.name {
			latestNodes[rec.FileRef] = node
		}
	}

	type parentResult struct {
		path string
		err  error
	}
	parentCache := make(map[uint64]parentResult)
	walkParentChain := func(frn uint64, preferLatest bool) (string, error) {
		var segments []string
		visited := make(map[uint64]struct{})
		cur := frn
		var base string
		parentErr := errUSNParentDepth
		for depth := 0; depth <= usnMaxParentDepth; depth++ {
			if isUSNRootFRN(cur) {
				base = normMount
				parentErr = nil
				break
			}
			if _, seen := visited[cur]; seen {
				parentErr = errUSNParentCycle
				break
			}
			visited[cur] = struct{}{}
			var lookupErr error
			if resolvePath != nil {
				p, err := resolvePath(cur)
				lookupErr = err
				if err == nil && p != "" {
					p = usnNormalizePath(p)
					if !usnPathWithin(p, normMount) {
						parentErr = errUSNOutsideVolume
						break
					}
					base = p
					parentErr = nil
					break
				}
			}
			var node usnLocalNode
			var ok bool
			if preferLatest {
				node, ok = latestNodes[cur]
			}
			if !ok {
				node, ok = localNodes[cur]
			}
			if !ok {
				parentErr = errUSNMissingParent
				if lookupErr != nil {
					parentErr = fmt.Errorf("%s at frn=%#x: %w", errUSNMissingParent, cur, lookupErr)
				}
				break
			}
			segments = append(segments, node.name)
			cur = node.parentFileRef
		}
		if parentErr != nil {
			return "", parentErr
		}
		full := base
		for i := len(segments) - 1; i >= 0; i-- {
			full = usnJoinPath(full, segments[i])
		}
		return full, nil
	}
	resolveParent := func(frn uint64) (string, error) {
		if cached, ok := parentCache[frn]; ok {
			return cached.path, cached.err
		}
		full, err := walkParentChain(frn, false)
		if err != nil && len(latestNodes) > 0 {
			if alt, altErr := walkParentChain(frn, true); altErr == nil {
				full, err = alt, nil
			}
		}
		parentCache[frn] = parentResult{path: full, err: err}
		return full, err
	}

	recordFallback := func(rec USNRecord, detail string) *USNChanges {
		res.RequiresFullScan = true
		res.FullScanReason = fmt.Sprintf("UnresolvedFRN usn=%d frn=%#x parent=%#x flags=%#x: %s",
			rec.USN, rec.FileRef, rec.ParentFileRef, rec.Reason, detail)
		return res
	}

	type usnPathCandidate struct {
		path      string
		renameNew bool
		usn       int64
		seq       int
	}
	var paths []usnPathCandidate
	var mustRescan []usnPathCandidate
	var securityChanged []usnPathCandidate
	for seq, rec := range records {
		isDir := rec.FileAttributes&usnFileAttrDirectory != 0
		var needPath, needRescan, needSecurity bool
		if isDir {
			hasRescan := rec.Reason&usnDirRescanMask != 0
			hasRemove := rec.Reason&usnDirRemoveMask != 0
			hasSecurity := rec.Reason&USNReasonSecurityChange != 0
			if !hasRescan && !hasRemove && !hasSecurity {
				continue
			}
			if hasRemove && rec.Reason&USNReasonFileDelete != 0 && rec.Reason&USNReasonRenameNewName == 0 {
				// Deleted directory (including create+delete in the same handle) goes to Paths
				// so Lstat removes the old subtree if gone or rescans if recreated.
				needPath = true
			} else if hasRescan {
				needRescan = true
			} else if hasRemove {
				needPath = true
			}
			if hasSecurity && !needRescan && !needPath {
				needSecurity = true
			}
		} else {
			if rec.Reason&usnFileRelevantMask == 0 {
				continue
			}
			needPath = true
		}

		// Skip root NTFS reserved metadata names before FRN resolution so kernel
		// metadata files never trigger false UnresolvedFRN fallbacks.
		if isUSNRootFRN(rec.ParentFileRef) && isUSNRootMetadataName(rec.Name) {
			continue
		}
		if !usnValidName(rec.Name) {
			return recordFallback(rec, "invalid entry name")
		}
		parentPath, err := resolveParent(rec.ParentFileRef)
		if err != nil {
			if isUSNExtendMetadataName(rec.Name) {
				continue
			}
			// A node both created and deleted within this single batch without
			// moving from an earlier location or altering hard links never
			// existed in the prior snapshot and no longer exists on disk.
			if rec.FileRef != 0 {
				allReasons := refReasons[rec.FileRef]
				if allReasons&USNReasonFileCreate != 0 &&
					allReasons&USNReasonFileDelete != 0 &&
					allReasons&(USNReasonRenameOldName|USNReasonHardLinkChange) == 0 {
					continue
				}
			}
			return recordFallback(rec, err.Error())
		}
		fullPath := usnJoinPath(parentPath, rec.Name)
		if !usnPathWithin(fullPath, normMount) {
			return recordFallback(rec, errUSNOutsideVolume.Error())
		}
		if isUSNMetadataPath(fullPath, normMount) {
			continue
		}
		if normCache != "" && usnPathWithin(fullPath, normCache) {
			continue
		}
		if rec.Reason&USNReasonHardLinkChange != 0 {
			res.HardLinkChanged = true
		}
		cand := usnPathCandidate{
			path:      fullPath,
			usn:       rec.USN,
			renameNew: rec.Reason&USNReasonRenameNewName != 0,
			seq:       seq,
		}
		if needRescan {
			mustRescan = append(mustRescan, cand)
		}
		if needPath {
			paths = append(paths, cand)
		}
		if needSecurity {
			securityChanged = append(securityChanged, cand)
		}
	}

	compactCandidates := func(cands []usnPathCandidate) []string {
		if len(cands) == 0 {
			return nil
		}
		slices.SortFunc(cands, func(a, b usnPathCandidate) int {
			if cmp := strings.Compare(strings.ToLower(a.path), strings.ToLower(b.path)); cmp != 0 {
				return cmp
			}
			// Coalesced entries keep their first slice position. The journal
			// sequence determines which spelling survived a later rename.
			if a.usn != b.usn {
				return cmp.Compare(b.usn, a.usn)
			}
			if a.renameNew != b.renameNew {
				if a.renameNew {
					return -1
				}
				return 1
			}
			if a.seq != b.seq {
				if a.seq > b.seq {
					return -1
				}
				return 1
			}
			return strings.Compare(a.path, b.path)
		})
		out := make([]string, 0, len(cands))
		for _, c := range cands {
			if len(out) > 0 && strings.EqualFold(out[len(out)-1], c.path) {
				continue
			}
			out = append(out, c.path)
		}
		return out
	}

	res.Paths = compactCandidates(paths)
	res.MustRescan = compactCandidates(mustRescan)
	res.SecurityChanged = compactCandidates(securityChanged)
	return res
}

func isUSNRootFRN(frn uint64) bool {
	return (frn & mftRefMask) == MFTRootRecord
}

func usnValidName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	return !strings.ContainsAny(name, `/\`) && !strings.ContainsRune(name, 0)
}

func usnNormalizeMount(mount string) string {
	p := strings.ReplaceAll(strings.TrimSpace(mount), "/", `\`)
	if len(p) == 2 && p[1] == ':' {
		return p + `\`
	}
	if len(p) >= 3 && p[1] == ':' && p[2] == '\\' {
		rest := strings.TrimRight(p[3:], `\`)
		if rest == "" {
			return p[:3]
		}
		return p[:3] + rest
	}
	return strings.TrimRight(p, `\`)
}

func usnNormalizePath(path string) string {
	p := strings.ReplaceAll(strings.TrimSpace(path), "/", `\`)
	if len(p) == 2 && p[1] == ':' {
		return p + `\`
	}
	if len(p) >= 3 && p[1] == ':' && p[2] == '\\' {
		rest := strings.TrimRight(p[3:], `\`)
		if rest == "" {
			return p[:3]
		}
		return p[:3] + rest
	}
	return strings.TrimRight(p, `\`)
}

func usnJoinPath(parent, name string) string {
	if parent == "" {
		return name
	}
	if strings.HasSuffix(parent, `\`) {
		return parent + name
	}
	return parent + `\` + name
}

func usnPathWithin(path, root string) bool {
	if root == "" {
		return false
	}
	if strings.HasSuffix(root, `\`) {
		return len(path) >= len(root) && strings.EqualFold(path[:len(root)], root)
	}
	if strings.EqualFold(path, root) {
		return true
	}
	return len(path) > len(root) && strings.EqualFold(path[:len(root)], root) && path[len(root)] == '\\'
}

func isUSNRootMetadataName(name string) bool {
	switch strings.ToLower(name) {
	case "$mft", "$mftmirr", "$logfile", "$volume", "$attrdef",
		"$bitmap", "$boot", "$badclus", "$secure", "$upcase",
		"$extend", "$usnjrnl":
		return true
	default:
		return false
	}
}

func isUSNExtendMetadataName(name string) bool {
	lower := strings.ToLower(name)
	if strings.HasPrefix(lower, "$txflog") {
		return true
	}
	switch lower {
	case "$usnjrnl", "$objid", "$quota", "$reparse", "$rmmetadata", "$txf", "$tops", "$deleted":
		return true
	default:
		return false
	}
}

func isUSNMetadataPath(fullPath, normMount string) bool {
	if !usnPathWithin(fullPath, normMount) {
		return false
	}
	rel := fullPath[len(normMount):]
	rel = strings.TrimPrefix(rel, `\`)
	if rel == "" {
		return false
	}
	first, _, _ := strings.Cut(rel, `\`)
	return isUSNRootMetadataName(first)
}
