package core

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	logFileName = "quick-cleaner.log"
	logOldName  = "quick-cleaner.log.1"
	logMaxBytes = 2 * 1024 * 1024
	logMaxAge   = 14 * 24 * time.Hour
)

type productLogWriter struct {
	mu       sync.Mutex
	dir      string
	file     *os.File
	size     int64
	maxBytes int64
	maxAge   time.Duration
	now      func() time.Time
}

var defaultProductLog = &productLogWriter{
	maxBytes: logMaxBytes,
	maxAge:   logMaxAge,
	now:      time.Now,
}

// InitProductLog opens the original-user log next to settings, prunes expired
// archive logs, and rotates when the active file exceeds 2MB. Failure is
// ignored: a cleaner must still run when the log cannot be written.
func InitProductLog(version string, elevated bool, pid int) {
	dir, ok := configDir()
	var file *os.File
	var size int64
	if ok {
		file, size = openProductLogAt(dir, logMaxBytes, logMaxAge, time.Now())
	}
	defaultProductLog.setTarget(dir, file, size)
	if file != nil {
		log.SetFlags(0)
		log.SetOutput(defaultProductLog)
	}
	state := "否"
	if elevated {
		state = "是"
	}
	log.Printf("===== QuickCleaner v%s 启动 | 提权=%s | pid=%d =====", version, state, pid)
}

// LogPanic records a recovered panic and flushes the log immediately. It never panics.
func LogPanic(where string, recovered any, stack []byte) {
	defer func() { recover() }()
	log.Printf("!!!!! panic 于 %s: %v\n调用栈:\n%s", where, recovered, stack)
	SyncProductLog()
}

// SyncProductLog flushes buffered product log writes to disk.
func SyncProductLog() {
	defaultProductLog.sync()
}

func (w *productLogWriter) sync() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file != nil {
		_ = w.file.Sync()
	}
}

func (w *productLogWriter) setTarget(dir string, file *os.File, size int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file != nil && w.file != file {
		_ = w.file.Close()
	}
	w.dir = dir
	w.file = file
	w.size = size
}

func (w *productLogWriter) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file != nil {
		_ = w.file.Sync()
		_ = w.file.Close()
		w.file = nil
		w.size = 0
	}
}

func (w *productLogWriter) clock() time.Time {
	if w.now != nil {
		return w.now()
	}
	return time.Now()
}

func (w *productLogWriter) Write(p []byte) (int, error) {
	text := strings.TrimRight(string(p), "\r\n")
	if text == "" {
		return len(p), nil
	}
	now := w.clock()
	line := fmt.Sprintf("[%s] %s\n", now.Format("2006-01-02 15:04:05.000"), text)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return len(p), nil
	}
	maxBytes := w.maxBytes
	if maxBytes <= 0 {
		maxBytes = logMaxBytes
	}
	if w.dir != "" && w.size > 0 && w.size+int64(len(line)) > maxBytes {
		w.rotateLocked(now)
		if w.file == nil {
			return len(p), nil
		}
	}
	n, err := w.file.WriteString(line)
	if err == nil {
		w.size += int64(n)
	}
	return len(p), nil
}

func (w *productLogWriter) rotateLocked(now time.Time) {
	if w.file != nil {
		_ = w.file.Close()
		w.file = nil
	}
	w.size = 0
	path := filepath.Join(w.dir, logFileName)
	old := filepath.Join(w.dir, logOldName)
	_ = os.Remove(old)
	_ = os.Rename(path, old)
	restrictExistingFile(old)
	maxAge := w.maxAge
	if maxAge <= 0 {
		maxAge = logMaxAge
	}
	pruneExpiredProductLog(w.dir, maxAge, now)
	file, size := openLogHandle(path)
	w.file = file
	w.size = size
}

func openProductLog(dir string) *os.File {
	file, _ := openProductLogAt(dir, logMaxBytes, logMaxAge, time.Now())
	return file
}

func openProductLogAt(dir string, maxBytes int64, maxAge time.Duration, now time.Time) (*os.File, int64) {
	if dir == "" {
		return nil, 0
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, 0
	}
	for _, name := range []string{logFileName, logOldName, "history.jsonl", "settings.json"} {
		restrictExistingFile(filepath.Join(dir, name))
	}
	pruneExpiredProductLog(dir, maxAge, now)
	path := filepath.Join(dir, logFileName)
	if info, err := os.Stat(path); err == nil && info.Size() > maxBytes {
		old := filepath.Join(dir, logOldName)
		_ = os.Remove(old)
		_ = os.Rename(path, old)
		restrictExistingFile(old)
	}
	return openLogHandle(path)
}

func openLogHandle(path string) (*os.File, int64) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, 0
	}
	if file.Chmod(0o600) != nil {
		_ = file.Close()
		return nil, 0
	}
	var size int64
	if info, err := file.Stat(); err == nil {
		size = info.Size()
	}
	return file, size
}

func pruneExpiredProductLog(dir string, maxAge time.Duration, now time.Time) {
	if dir == "" || maxAge <= 0 {
		return
	}
	old := filepath.Join(dir, logOldName)
	info, err := os.Stat(old)
	if err != nil {
		return
	}
	if now.Sub(info.ModTime()) > maxAge {
		_ = os.Remove(old)
	}
}
