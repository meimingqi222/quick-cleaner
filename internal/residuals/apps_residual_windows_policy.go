package residuals

import (
	"context"
	"encoding/binary"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/meimingqi222/quick-cleaner/internal/cleaner"
	"github.com/meimingqi222/quick-cleaner/internal/core"
	"github.com/meimingqi222/quick-cleaner/internal/rules"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

type windowsResidualReader interface {
	KeyExists(root, path string) bool
	Subkeys(root, path string) []string
	SubkeysChecked(root, path string) ([]string, error)
	Values(root, path string) map[string]string
	Value(root, path, name string) string
	Expand(string) string
	ShortcutTargets(path, executable string) bool
}
type windowsResidualRoots struct {
	data, shortcuts []string
	local, system   string
}
type windowsResidualContext struct {
	name, token, publisher, install string
	// generations are the version evidence this product owns inside a shared
	// family directory: dotted major.minor from Version plus any year in the name.
	generations []string
	// shortToken is the display name with a trailing version removed, when that
	// differs from token; the half-length rule in matches needs it.
	shortToken string
	nameWords  []string
	exes       []string
	snapshot   *rules.RuleSnapshot
	// suiteFamilyInstalled reports that products of the suite family are still
	// registered with Windows Installer while residuals are being scanned: the
	// install tree then holds live product files and is not safe residue.
	suiteFamilyInstalled bool
}

// windowsResidualShortName drops a trailing version from a display name.
//
// Windows installers commonly put the version in DisplayName ("MiniMax Code
// 3.0.74"), which lengthens the name enough that matches rejects the "MiniMax"
// folder the app leaves behind in %APPDATA%. Names whose remainder is too short
// or too generic keep their full form, so nothing is matched on "App".
func windowsResidualShortName(name string) string {
	fields := strings.Fields(name)
	for len(fields) > 1 {
		last := fields[len(fields)-1]
		if len(last) > 1 && (last[0] == 'v' || last[0] == 'V') && versionNumber(last[1:]) {
			last = last[1:]
		}
		if !versionNumber(last) {
			break
		}
		fields = fields[:len(fields)-1]
	}
	short := strings.Join(fields, " ")
	if short == name || !IsSafeAppToken(short) || utf8.RuneCountInString(windowsResidualName(short)) < 3 {
		return name
	}
	return short
}

// versionNumber reports whether s is dotted digits, as in "3.0.74" or "24".
func versionNumber(s string) bool {
	if s == "" {
		return false
	}
	for _, part := range strings.Split(s, ".") {
		if part == "" {
			return false
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return false
			}
		}
	}
	return true
}

func windowsResidualName(text string) string {
	return cases.Lower(language.Und, cases.HandleFinalSigma(false)).String(strings.Map(func(c rune) rune {
		if unicode.IsLetter(c) || unicode.IsNumber(c) || unicode.Is(unicode.Other_Alphabetic, c) {
			return c
		}
		return -1
	}, text))
}
func windowsResidualToken(text string) string {
	return strings.TrimSpace(strings.Map(func(c rune) rune {
		if unicode.IsLetter(c) || unicode.IsNumber(c) || unicode.Is(unicode.Other_Alphabetic, c) || c == '_' || c == '-' || c == ' ' {
			return c
		}
		return -1
	}, strings.TrimSpace(text)))
}
func windowsResidualWords(text string) []string {
	var out []string
	var word strings.Builder
	flush := func() {
		if word.Len() > 0 {
			out = append(out, word.String())
			word.Reset()
		}
	}
	for _, c := range text {
		if unicode.IsLetter(c) || unicode.IsNumber(c) || unicode.Is(unicode.Other_Alphabetic, c) {
			word.WriteRune(unicode.ToLower(c))
		} else {
			flush()
		}
	}
	flush()
	return out
}
func (c windowsResidualContext) matchable() bool {
	return utf8.RuneCountInString(c.name) >= 3 && IsSafeAppToken(c.token)
}
func (c windowsResidualContext) matches(text string) bool {
	if !c.matchable() {
		return false
	}
	n := windowsResidualName(text)
	size := utf8.RuneCountInString(n)
	if size < 3 {
		return false
	}
	reverse := strings.Contains(c.name, n) && size*2 >= utf8.RuneCountInString(c.name) && !slices.Contains(c.list("generic_folder_names"), n)
	forward := strings.Contains(n, c.name)
	// One bare word is not ownership evidence inside a longer concatenated
	// brand: Factory must not claim FormatFactory.
	if forward && len(c.nameWords) == 1 && n != c.name {
		forward = slices.Contains(windowsResidualWords(text), c.nameWords[0])
	}
	return forward || reverse
}
func (c windowsResidualContext) mentions(text string) bool {
	if c.install == "" {
		return false
	}
	return windowsPathMentions(text, c.install)
}

func windowsPathMentions(text, install string) bool {
	if install == "" || text == "" {
		return false
	}
	haystack := strings.ReplaceAll(asciiLower(text), "/", `\`)
	needle := strings.TrimRight(strings.ReplaceAll(asciiLower(install), "/", `\`), `\`)
	if needle == "" {
		return false
	}
	for offset := 0; offset <= len(haystack)-len(needle); {
		idx := strings.Index(haystack[offset:], needle)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(needle)
		if windowsPathStartBoundary(haystack, start) && windowsPathEndBoundary(haystack, end) {
			return true
		}
		offset = start + 1
	}
	return false
}

func windowsPathStartBoundary(s string, start int) bool {
	if start == 0 {
		return true
	}
	prev := s[start-1]
	return !isASCIIWord(prev)
}

func windowsPathEndBoundary(s string, end int) bool {
	if end >= len(s) {
		return true
	}
	next := s[end]
	if next == '\\' {
		return true
	}
	switch next {
	// A space is not a boundary: "Foo Insiders" and "Foo (old)" are sibling
	// installs. Unquoted install paths followed by arguments go unmatched,
	// which keeps their entries out rather than claiming a neighbour's.
	case '"', '\'', '\r', '\n', ';', '|', ',', '>', '*', ')', ']', '}', '?':
		return true
	}
	return false
}

func isASCIIWord(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}
func windowsResidualExeNameChar(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.Is(unicode.Other_Alphabetic, r) || r == '_' || r == '-' || r == '.'
}

// Task and registry command lines are text, not parsed executables. Require
// basename boundaries so update.exe cannot own EdgeUpdate.exe or CCUpdate.exe.
func windowsResidualExeMentioned(text, exe string) bool {
	text, exe = asciiLower(text), asciiLower(exe)
	if exe == "" || len(text) < len(exe) {
		return false
	}
	for offset := 0; offset <= len(text)-len(exe); {
		at := strings.Index(text[offset:], exe)
		if at < 0 {
			return false
		}
		at += offset
		end := at + len(exe)
		before := true
		if at > 0 {
			r, _ := utf8.DecodeLastRuneInString(text[:at])
			before = !windowsResidualExeNameChar(r)
		}
		after := true
		if end < len(text) {
			r, _ := utf8.DecodeRuneInString(text[end:])
			after = !windowsResidualExeNameChar(r)
		}
		if before && after {
			return true
		}
		offset = at + 1
	}
	return false
}
func (c windowsResidualContext) mentionsExe(text string) bool {
	return slices.ContainsFunc(c.exes, func(exe string) bool { return windowsResidualExeMentioned(text, exe) })
}
func (c windowsResidualContext) list(key string) []string {
	return c.snapshot.List("residual-windows", key)
}
func (c windowsResidualContext) anchor(key string) string {
	v := c.list(key)
	if len(v) == 0 {
		return ""
	}
	return v[0]
}
func newWindowsResidualContext(app InstalledApp, snapshot *rules.RuleSnapshot) windowsResidualContext {
	name := windowsResidualShortName(app.Name)
	c := windowsResidualContext{name: windowsResidualName(name), token: windowsResidualToken(app.Name), publisher: windowsResidualToken(app.Publisher), nameWords: windowsResidualWords(name), snapshot: snapshot}
	if short := windowsResidualToken(name); short != c.token && IsSafeAppToken(short) {
		c.shortToken = short
	}
	c.generations = windowsResidualGenerations(app.Name, app.Version)
	if app.InstallLocation != nil && !cleaner.IsSystemRootDir(*app.InstallLocation) {
		c.install = cleaner.Norm(*app.InstallLocation)
		if len(c.install) <= 3 {
			c.install = ""
		}
	}
	genericExes := snapshot.List("residual-windows", "generic_executable_names")
	push := func(name string) {
		name = asciiLower(name)
		if strings.HasSuffix(name, ".exe") && !slices.Contains(genericExes, name) && !slices.Contains(c.exes, name) {
			c.exes = append(c.exes, name)
		}
	}
	for _, value := range []*string{app.DisplayIcon, app.UninstallString} {
		if value != nil {
			text := strings.TrimSpace(strings.Trim(strings.SplitN(*value, ",", 2)[0], `"`))
			push(filepath.Base(text))
		}
	}
	if c.install != "" && app.InstallLocation != nil {
		for _, entry := range windowsResidualEntries(*app.InstallLocation, 300) {
			push(entry.Name())
		}
	}
	return c
}

func windowsResidualEntries(path string, limit int) []os.DirEntry {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	entries, _ := f.ReadDir(limit)
	return entries
}
func windowsResidualSize(ctx context.Context, path string) uint64 {
	if size, ok := core.IndexedDirectorySize(ctx, path); ok {
		return size
	}
	var size uint64
	_ = filepath.WalkDir(path, func(_ string, entry fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil && entry.Type().IsRegular() {
			if md, err := entry.Info(); err == nil && md.Size() > 0 {
				size += uint64(md.Size())
			}
		}
		return nil
	})
	return size
}
func windowsResidualWalk(ctx context.Context, root string, depth, budget int, visit func(string, fs.DirEntry)) {
	count := 0
	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || rel == "." {
			return nil
		}
		d := len(strings.Split(rel, string(filepath.Separator)))
		if d > depth {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if count >= budget {
			return fs.SkipAll
		}
		count++
		visit(path, entry)
		return nil
	})
}
func windowsResidualFile(ctx context.Context, path string, source ResidualSource, confidence Confidence, directory bool) (ResidualItem, bool) {
	md, err := os.Lstat(path)
	if err != nil || cleaner.IsProtectedResidualPath(path) {
		return ResidualItem{}, false
	}
	kind := ResidualFile
	if directory || md.IsDir() {
		kind = ResidualDirectory
	}
	return NewResidualItem(ResidualKind{Type: kind, Path: path, Bytes: windowsResidualSize(ctx, path)}, source, confidence), true
}

func scanWindowsAppResiduals(ctx context.Context, app InstalledApp, reader windowsResidualReader, roots windowsResidualRoots) (ResidualScanResult, error) {
	result := ResidualScanResult{AppName: app.Name, AppID: app.ID}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	snapshot, err := rules.CurrentRules()
	if err != nil {
		return result, err
	}
	rule := core.NewRuleRef(snapshot, "residual-windows", "")
	if app.Discovery != nil && app.Discovery.Rule != nil {
		rule = *app.Discovery.Rule
		if rule.Snapshot() != nil {
			snapshot = rule.Snapshot()
		}
	}
	c := newWindowsResidualContext(app, snapshot)
	if app.Suite != nil {
		c.suiteFamilyInstalled = SuiteFamilyProductsRegistered(ctx, app.Suite.ID)
	}
	items := scanWindowsResidualFiles(ctx, app, c, reader, roots)
	items = append(items, scanWindowsResidualRegistry(ctx, app, c, reader)...)
	if app.Discovery != nil {
		for n := range items {
			i := &items[n]
			exactShortcut := i.Kind.Type == ResidualFile && slices.ContainsFunc(app.Discovery.Shortcuts, func(p string) bool { return cleaner.Norm(p) == cleaner.Norm(i.Kind.Path) }) && reader.ShortcutTargets(i.Kind.Path, app.Discovery.Executable)
			if i.Source != ResidualInstallDir && !exactShortcut {
				i.Confidence = Possible
			}
		}
		// Preserve the final discovery plan's frozen observations. Do not capture
		// fresh identities for artifacts whose absence/identity was already frozen.
		if plan := app.Discovery.Plan; plan != nil && plan.Installation() != nil {
			for n := range items {
				i := &items[n]
				observedShortcut := i.Source == ResidualShortcut && slices.ContainsFunc(app.Discovery.Shortcuts, func(p string) bool { return cleaner.Norm(p) == cleaner.Norm(i.Kind.Path) })
				if i.Source != ResidualInstallDir && !observedShortcut {
					continue
				}
				id, err := plan.Installation().ScannedIdentity(i.Kind.Path)
				if err != nil {
					return result, err
				}
				i.Identity = id
			}
		}
	}
	items = DedupeResiduals(items)
	sort.SliceStable(items, func(i, j int) bool { return items[i].Confidence > items[j].Confidence })
	for n := range items {
		items[n].Rule = &rule
		result.TotalFileSize += items[n].Size()
	}
	result.Items = items
	return result, ctx.Err()
}

func verifyWindowsAppResiduals(ctx context.Context, items []ResidualItem, r windowsResidualReader, system string) ([]ResidualItem, error) {
	ctx = core.WithoutSizeIndexes(ctx)
	out := make([]ResidualItem, 0, len(items))
	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		present := false
		switch item.Kind.Type {
		case ResidualFile, ResidualDirectory:
			_, err := os.Stat(item.Kind.Path)
			present = err == nil
			if present && item.Kind.Type == ResidualDirectory {
				item.Kind.Bytes = windowsResidualSize(ctx, item.Kind.Path)
			}
		case ResidualRegistryKey:
			present = r.KeyExists(item.Kind.Root.Label(), item.Kind.Path)
		case ResidualRegistryValue:
			for name := range r.Values(item.Kind.Root.Label(), item.Kind.Path) {
				present = present || strings.EqualFold(name, item.Kind.Name)
			}
		case ResidualScheduledTask:
			rel := strings.ReplaceAll(strings.TrimLeft(item.Kind.Path, `\`), `\`, string(filepath.Separator))
			if rel != "" {
				_, err := os.Stat(filepath.Join(system, "System32", "Tasks", rel))
				present = err == nil
			}
		}
		if present {
			out = append(out, item)
		}
	}
	return out, ctx.Err()
}

func windowsResidualTaskText(data []byte) string {
	if len(data) >= 2 && (data[0] == 255 && data[1] == 254 || data[0] == 254 && data[1] == 255) {
		var words []uint16
		var order binary.ByteOrder = binary.LittleEndian
		if data[0] == 254 {
			order = binary.BigEndian
		}
		for data = data[2:]; len(data) >= 2; data = data[2:] {
			words = append(words, order.Uint16(data))
		}
		return string(utf16.Decode(words))
	}
	return strings.ToValidUTF8(string(data), "\ufffd")
}

func windowsResidualGenerations(name, version string) []string {
	var out []string
	parts := strings.Split(strings.TrimSpace(version), ".")
	if len(parts) >= 2 && versionNumber(parts[0]) && versionNumber(parts[1]) {
		out = append(out, parts[0]+"."+parts[1])
	}
	for _, word := range strings.Fields(name) {
		if windowsResidualYear(word) {
			out = append(out, word)
		}
	}
	return out
}

func windowsResidualYear(word string) bool {
	if len(word) != 4 || !versionNumber(word) {
		return false
	}
	return strings.HasPrefix(word, "19") || strings.HasPrefix(word, "20")
}

// windowsResidualGenerationMarker reports whether a directory name is a version
// generation marker: dotted digits like 11.0/17.1.2 or a four-digit year.
func windowsResidualGenerationMarker(name string) bool {
	name = strings.TrimSpace(name)
	if windowsResidualYear(name) {
		return true
	}
	return strings.Contains(name, ".") && versionNumber(name)
}
