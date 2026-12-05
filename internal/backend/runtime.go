package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
)

const (
	kindResult              int32 = 0
	kindError               int32 = 1
	kindBinaryResult        int32 = 2
	kindDownloadProgress    int32 = 10
	kindLibraryScanProgress int32 = 11
	kindInboundCall         int32 = 12
	kindLog                 int32 = 13
)

// Config holds initialization paths and host metadata for mornye-desktop.
type Config struct {
	AppSupportDir string `json:"app_support_dir"`
	DocumentsDir  string `json:"documents_dir"`
	TempDir       string `json:"temp_dir"`
	FFmpegPath    string `json:"ffmpeg_path,omitempty"`
	FFprobePath   string `json:"ffprobe_path,omitempty"`
	AppVersion    string `json:"app_version"`
}

// CallError represents an error returned by mornye-desktop.
type CallError struct {
	Code    string          `json:"code"`
	Message string          `json:"message"`
	Details json.RawMessage `json:"details,omitempty"`
}

func (e *CallError) Error() string {
	if e.Code != "" && e.Code != "ERROR" {
		return fmt.Sprintf("%s: %s", e.Code, e.Message)
	}
	return e.Message
}

type callReply struct {
	kind int32
	data []byte
}

var (
	nextCallID atomic.Uint64

	pendingMu sync.Mutex
	pending   = make(map[uint64]chan callReply)

	initOnce    sync.Once
	initErr     error
	initialized atomic.Bool

	// ErrNotInitialized is returned by Call when Init has not completed.
	ErrNotInitialized = errors.New("mornye backend runtime not initialized")

	progressMu      sync.RWMutex
	progressSeq     int64
	progressReset   int64
	progressItems   = make(map[string]ProgressItem)
	progressItemSeq = make(map[string]int64)
	progressRemoved = make(map[string]int64)
)

// ProgressItem mirrors mornye-core's ItemProgress JSON payload.
type ProgressItem struct {
	ItemID        string  `json:"item_id"`
	BytesTotal    int64   `json:"bytes_total"`
	BytesReceived int64   `json:"bytes_received"`
	Progress      float64 `json:"progress"`
	SpeedMbps     float64 `json:"speed_mbps"`
	IsDownloading bool    `json:"is_downloading"`
	Status        string  `json:"status"`
	Stage         string  `json:"stage,omitempty"`
}

// ProgressDelta mirrors the delta update payload pushed by mornye-desktop.
type ProgressDelta struct {
	Seq     int64                   `json:"seq"`
	Reset   bool                    `json:"reset,omitempty"`
	Items   map[string]ProgressItem `json:"items,omitempty"`
	Removed []string                `json:"removed,omitempty"`
}

// MultiProgress mirrors getAllDownloadProgress JSON output.
type MultiProgress struct {
	Items map[string]ProgressItem `json:"items"`
}

func dispatchCallback(id uint64, kind int32, data []byte) {
	if id == 0 {
		handlePushedEvent(kind, data)
		return
	}

	pendingMu.Lock()
	ch, ok := pending[id]
	if ok {
		delete(pending, id)
	}
	pendingMu.Unlock()

	if ok {
		ch <- callReply{kind: kind, data: data}
	}
}

func handlePushedEvent(kind int32, data []byte) {
	switch kind {
	case kindDownloadProgress:
		var delta ProgressDelta
		if err := json.Unmarshal(data, &delta); err != nil {
			return
		}
		applyProgressDelta(delta)
	case kindLog:
		var entry struct {
			Level   string `json:"level"`
			Tag     string `json:"tag"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(data, &entry); err == nil && entry.Message != "" {
			log.Printf("[%s:%s] %s", entry.Tag, entry.Level, entry.Message)
		}
	case kindLibraryScanProgress, kindInboundCall:
		// Ignored unless explicitly subscribed by callers.
	}
}

func applyProgressDelta(delta ProgressDelta) {
	progressMu.Lock()
	defer progressMu.Unlock()

	if delta.Reset {
		progressItems = make(map[string]ProgressItem)
		progressItemSeq = make(map[string]int64)
		progressRemoved = make(map[string]int64)
		progressReset = delta.Seq
	}
	for id, item := range delta.Items {
		progressItems[id] = item
		progressItemSeq[id] = delta.Seq
		delete(progressRemoved, id)
	}
	for _, id := range delta.Removed {
		delete(progressItems, id)
		delete(progressItemSeq, id)
		progressRemoved[id] = delta.Seq
	}
	if delta.Seq > progressSeq || delta.Reset {
		progressSeq = delta.Seq
	}
}

// ApplyProgressDeltaForTest injects a progress delta event for unit testing.
func ApplyProgressDeltaForTest(delta ProgressDelta) {
	applyProgressDelta(delta)
}

// GetDownloadProgressDelta returns buffered progress updates after sinceSeq.
func GetDownloadProgressDelta(sinceSeq int64) ProgressDelta {
	progressMu.RLock()
	defer progressMu.RUnlock()

	res := ProgressDelta{
		Seq: progressSeq,
	}
	if sinceSeq <= 0 || sinceSeq < progressReset {
		res.Reset = true
		if len(progressItems) > 0 {
			res.Items = make(map[string]ProgressItem, len(progressItems))
			for id, item := range progressItems {
				res.Items[id] = item
			}
		}
		return res
	}

	for id, seq := range progressItemSeq {
		if seq > sinceSeq {
			if res.Items == nil {
				res.Items = make(map[string]ProgressItem)
			}
			res.Items[id] = progressItems[id]
		}
	}
	for id, seq := range progressRemoved {
		if seq > sinceSeq {
			res.Removed = append(res.Removed, id)
		}
	}
	return res
}

// Init initializes the mornye-desktop runtime and subscribes to download progress events.
func Init(cfg Config) error {
	initOnce.Do(func() {
		if cfg.AppVersion == "" {
			cfg.AppVersion = "5.5.0"
		}
		if cfg.TempDir == "" {
			cfg.TempDir = os.TempDir()
		}
		if cfg.FFmpegPath == "" {
			if p, err := exec.LookPath("ffmpeg"); err == nil {
				cfg.FFmpegPath = p
			}
		}
		if cfg.FFprobePath == "" {
			if p, err := exec.LookPath("ffprobe"); err == nil {
				cfg.FFprobePath = p
			}
		}

		if cfg.AppSupportDir != "" {
			if abs, err := filepath.Abs(cfg.AppSupportDir); err == nil {
				cfg.AppSupportDir = abs
			}
		}
		if cfg.DocumentsDir != "" {
			if abs, err := filepath.Abs(cfg.DocumentsDir); err == nil {
				cfg.DocumentsDir = abs
			}
		}

		raw, err := json.Marshal(cfg)
		if err != nil {
			initErr = err
			return
		}
		if err := nativeInit(raw); err != nil {
			initErr = err
			return
		}
		if err := nativeSubscribe(kindDownloadProgress); err != nil {
			initErr = err
			return
		}
		initialized.Store(true)
	})
	return initErr
}

// Call invokes a mornye-desktop method and returns the raw JSON reply payload.
func Call(ctx context.Context, method string, args any) (json.RawMessage, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !initialized.Load() {
		return nil, ErrNotInitialized
	}

	var argsBytes []byte
	if args != nil {
		var err error
		argsBytes, err = json.Marshal(args)
		if err != nil {
			return nil, fmt.Errorf("marshal %s args: %w", method, err)
		}
	}

	id := nextCallID.Add(1)
	ch := make(chan callReply, 1)

	pendingMu.Lock()
	pending[id] = ch
	pendingMu.Unlock()

	if err := nativeCall(id, method, argsBytes, nil); err != nil {
		pendingMu.Lock()
		delete(pending, id)
		pendingMu.Unlock()
		return nil, err
	}

	select {
	case reply := <-ch:
		switch reply.kind {
		case kindResult, kindBinaryResult:
			return json.RawMessage(reply.data), nil
		case kindError:
			var ce CallError
			if err := json.Unmarshal(reply.data, &ce); err != nil {
				return nil, fmt.Errorf("%s failed: %s", method, string(reply.data))
			}
			return nil, &ce
		default:
			return nil, fmt.Errorf("%s returned unexpected callback kind %d", method, reply.kind)
		}
	case <-ctx.Done():
		_ = nativeCancel(id)
		pendingMu.Lock()
		delete(pending, id)
		pendingMu.Unlock()
		return nil, ctx.Err()
	}
}

// CallString invokes a mornye-desktop method whose JSON result is a string.
func CallString(ctx context.Context, method string, args any) (string, error) {
	raw, err := Call(ctx, method, args)
	if err != nil {
		return "", err
	}
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	var out string
	if err := json.Unmarshal(raw, &out); err != nil {
		// Some methods return unquoted JSON objects directly (e.g. getBackendImplementations).
		return string(raw), nil
	}
	return out, nil
}

// CallBool invokes a mornye-desktop method whose JSON result is a boolean.
func CallBool(ctx context.Context, method string, args any) (bool, error) {
	raw, err := Call(ctx, method, args)
	if err != nil {
		return false, err
	}
	var out bool
	if err := json.Unmarshal(raw, &out); err != nil {
		return false, fmt.Errorf("decode %s bool reply: %w", method, err)
	}
	return out, nil
}

// CallVoid invokes a mornye-desktop method and discards a null/empty result.
func CallVoid(ctx context.Context, method string, args any) error {
	_, err := Call(ctx, method, args)
	return err
}
