package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"mime"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"sabuj.in/flacapi/internal/backend"
)

const (
	qualityLossless   = "LOSSLESS"
	statusPreparing   = "preparing"
	statusDownloading = "downloading"
	statusFinalizing  = "finalizing"
	statusCompleted   = "completed"
	statusFailed      = "failed"

	errInvalidJSON   = "Invalid JSON"
	errInternalError = "Internal Error"
	keyItemID        = "item_id"
	keyISRC          = "isrc"
)

// SignedSessionExtensions lists extensions that use signed-session verification challenges.
var SignedSessionExtensions = []string{
	"amazon",
	"beatport",
	"deezer",
	"qobuz-web",
	"tidal-web",
}

// DownloadState tracks asynchronous background download tasks.
type DownloadState struct {
	mu           sync.RWMutex
	ItemID       string             `json:"itemId"`
	Status       string             `json:"status"` // preparing, downloading, finalizing, completed, failed
	Error        string             `json:"error,omitempty"`
	FilePath     string             `json:"-"`
	StagingDir   string             `json:"-"`
	CreatedAt    time.Time          `json:"-"`
	LastAccessed time.Time          `json:"-"`
	cancel       context.CancelFunc `json:"-"`
}

// Snapshot returns a synchronized copy of a task's mutable state fields.
func (s *DownloadState) Snapshot() (status, errMsg, filePath, stagingDir string, createdAt time.Time) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.Status, s.Error, s.FilePath, s.StagingDir, s.CreatedAt
}

// Cancel invokes the task's context cancel function if one is attached.
func (s *DownloadState) Cancel() {
	s.mu.RLock()
	cancelFn := s.cancel
	s.mu.RUnlock()
	if cancelFn != nil {
		cancelFn()
	}
}

// DownloadStates is a thread-safe map tracking all active and completed downloads.
var DownloadStates sync.Map // map[string]*DownloadState

type persistentDownloadState struct {
	ItemID       string    `json:"itemId"`
	Status       string    `json:"status"`
	Error        string    `json:"error,omitempty"`
	FilePath     string    `json:"filePath"`
	CreatedAt    time.Time `json:"createdAt"`
	LastAccessed time.Time `json:"lastAccessed"`
}

func saveDownloadStates() {
	stateFileMu.Lock()
	defer stateFileMu.Unlock()

	states := make(map[string]*persistentDownloadState)
	DownloadStates.Range(func(key, value interface{}) bool {
		s := value.(*DownloadState)
		s.mu.RLock()
		states[key.(string)] = &persistentDownloadState{
			ItemID:       s.ItemID,
			Status:       s.Status,
			Error:        s.Error,
			FilePath:     s.FilePath,
			CreatedAt:    s.CreatedAt,
			LastAccessed: s.LastAccessed,
		}
		s.mu.RUnlock()
		return true
	})

	data, err := json.MarshalIndent(states, "", "  ")
	if err != nil {
		log.Printf("[Storage] Failed to marshal download states: %v", err)
		return
	}

	filePath := filepath.Join(DataDir, "download_states.json")
	tmpFile, tmpErr := os.CreateTemp(DataDir, "download_states-*.tmp")
	if tmpErr != nil {
		if writeErr := os.WriteFile(filePath, data, 0644); writeErr != nil {
			log.Printf("[Storage] Failed to write download states file: %v", writeErr)
		}
		return
	}
	tmpPath := tmpFile.Name()
	if _, writeErr := tmpFile.Write(data); writeErr != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		log.Printf("[Storage] Failed to write download states temp file: %v", writeErr)
		return
	}
	if closeErr := tmpFile.Close(); closeErr != nil {
		_ = os.Remove(tmpPath)
		log.Printf("[Storage] Failed to close download states temp file: %v", closeErr)
		return
	}
	if renameErr := os.Rename(tmpPath, filePath); renameErr != nil {
		_ = os.Remove(tmpPath)
		if writeErr := os.WriteFile(filePath, data, 0644); writeErr != nil {
			log.Printf("[Storage] Failed to write download states file: %v", writeErr)
		}
	}
}

// LoadDownloadStates restores persisted download states from disk and marks interrupted jobs as failed.
func LoadDownloadStates() {
	filePath := filepath.Join(DataDir, "download_states.json")
	data, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return
		}
		log.Printf("[Storage] Failed to read download states: %v", err)
		return
	}

	var states map[string]*persistentDownloadState
	if err := json.Unmarshal(data, &states); err != nil {
		log.Printf("[Storage] Failed to unmarshal download states: %v", err)
		return
	}

	for k, v := range states {
		if v.Status == statusPreparing || v.Status == statusDownloading || v.Status == statusFinalizing {
			v.Status = statusFailed
			v.Error = "Download interrupted by server restart"
		}

		DownloadStates.Store(k, &DownloadState{
			ItemID:       v.ItemID,
			Status:       v.Status,
			Error:        v.Error,
			FilePath:     v.FilePath,
			CreatedAt:    v.CreatedAt,
			LastAccessed: v.LastAccessed,
		})
	}

	saveDownloadStates()
}

// DataDir is the primary root folder for app data and default relative path resolving.
var DataDir = "./data"

// DefaultDownloadDir is the active fallback directory for audio downloads.
var DefaultDownloadDir = "./downloads"

// ConversionStrategy dictates handling of lossless containers returned by the backend.
// Accepted values: "ORIGINAL" (default, preserves native extensions like .m4a), "FORCE_FLAC".
var ConversionStrategy = "ORIGINAL"

// AdditionalAllowedDirs stores extra paths permitted for file delivery.
var AdditionalAllowedDirs []string

var (
	getInstalledExtensions  = backend.GetInstalledExtensions
	getExtensionPendingAuth = backend.GetExtensionPendingAuth
	completeSessionGrant    = backend.CompleteExtensionSessionGrant
	queueCallbackURL        = backend.QueueExtensionCallbackURL
	processPendingCallbacks = backend.ProcessPendingExtensionCallbacks
	searchDeezerByISRC      = backend.SearchDeezerByISRC
	customSearchExtension   = backend.CustomSearchWithExtension

	stateFileMu       sync.Mutex
	stagingCounter    atomic.Uint64
	safeItemIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
)

func writeJSON(w http.ResponseWriter, status int, payload interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, errCode, message string) {
	writeJSON(w, status, map[string]interface{}{
		"success": false,
		"error":   errCode,
		"message": message,
	})
}

func writeRawJSON(w http.ResponseWriter, raw string) {
	if strings.TrimSpace(raw) == "" {
		raw = "null"
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(raw))
}

func isWithinDir(baseDir, targetPath string) bool {
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return false
	}
	absTarget, err := filepath.Abs(targetPath)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(absBase, absTarget)
	if err != nil {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != ".."
}

// SafePath checks if the given path is safe and stays within DataDir or AdditionalAllowedDirs.
func SafePath(unsafePath string) (string, error) {
	if unsafePath == "" {
		return "", fmt.Errorf("empty path")
	}
	cleaned := filepath.Clean(unsafePath)

	var targetPath string
	if filepath.IsAbs(cleaned) {
		targetPath = cleaned
	} else {
		targetPath = filepath.Join(DataDir, cleaned)
	}

	absTarget, err := filepath.Abs(targetPath)
	if err != nil {
		return "", fmt.Errorf("failed to get absolute path: %w", err)
	}

	if isWithinDir(DataDir, absTarget) {
		return absTarget, nil
	}

	for _, dir := range AdditionalAllowedDirs {
		if dir != "" && isWithinDir(dir, absTarget) {
			return absTarget, nil
		}
	}

	return "", fmt.Errorf("access denied: path is outside of allowed directory boundaries")
}

func updateStateStatus(itemID, status, errStr string) {
	if val, ok := DownloadStates.Load(itemID); ok {
		state := val.(*DownloadState)
		state.mu.Lock()
		state.Status = status
		state.Error = errStr
		state.LastAccessed = time.Now()
		state.mu.Unlock()
		saveDownloadStates()
	}
}

func updateStateFailed(itemID, errStr string) {
	if val, ok := DownloadStates.Load(itemID); ok {
		state := val.(*DownloadState)
		state.mu.Lock()
		state.Status = statusFailed
		state.Error = errStr
		state.LastAccessed = time.Now()
		state.mu.Unlock()
		saveDownloadStates()
	}
}

func updateStateCompleted(itemID, filePath string) {
	if val, ok := DownloadStates.Load(itemID); ok {
		state := val.(*DownloadState)
		state.mu.Lock()
		state.Status = statusCompleted
		state.FilePath = filePath
		state.LastAccessed = time.Now()
		state.mu.Unlock()
		saveDownloadStates()
	}
}

func runAsyncDownload(ctx context.Context, itemID, stagingDir string, reqMap map[string]interface{}, finalTargetDir string, reqConvStrat string) {
	// 1. Setup unique staging directory
	_ = os.RemoveAll(stagingDir)
	if err := os.MkdirAll(stagingDir, 0755); err != nil {
		updateStateFailed(itemID, fmt.Sprintf("Failed to create staging directory: %v", err))
		return
	}
	defer os.RemoveAll(stagingDir)

	// Grant temporary download directory access to mornye-desktop
	dirToken, err := backend.AcquireDownloadDirectory(stagingDir)
	if err != nil {
		updateStateFailed(itemID, fmt.Sprintf("Failed to acquire staging directory access: %v", err))
		return
	}
	defer func() {
		_ = backend.ReleaseDownloadDirectory(dirToken)
	}()

	reqMap["output_dir"] = stagingDir
	reqMap["use_extensions"] = true

	// Enrich missing metadata from ISRC before dispatching to download planner
	enrichRequestMetadataFromISRC(ctx, reqMap)

	quality, _ := reqMap["quality"].(string)
	updateStateStatus(itemID, statusDownloading, "")

	result, downloadErr := backend.DownloadByStrategy(ctx, reqMap)
	if downloadErr != nil {
		updateStateFailed(itemID, fmt.Sprintf("Download failed: %v", downloadErr))
		return
	}

	var respMap map[string]interface{}
	if err := json.Unmarshal([]byte(result), &respMap); err != nil {
		updateStateFailed(itemID, fmt.Sprintf("Invalid response from backend: %v", err))
		return
	}

	success, _ := respMap["success"].(bool)
	filePath := getStringAny(respMap, "file_path", "FilePath")

	if !success || filePath == "" {
		errMsg := getStringAny(respMap, "error", "message")
		if errMsg == "" {
			errMsg = "Unknown backend error"
		}
		if errType := getStringAny(respMap, "error_type"); errType != "" && !strings.HasPrefix(errMsg, errType+":") {
			errMsg = fmt.Sprintf("%s: %s", errType, errMsg)
		}
		updateStateFailed(itemID, errMsg)
		return
	}

	updateStateStatus(itemID, statusFinalizing, "")

	// Lossless Verification
	if isLosslessRequest(quality) {
		if !isLosslessCodec(filePath) {
			_ = os.Remove(filePath)
			updateStateFailed(itemID, "quality_rejected: Provided stream failed final lossless assertion test")
			return
		}
	}

	coverURL := getStringAny(respMap, "cover_url", "CoverURL")
	if coverURL == "" {
		coverURL = getStringAny(reqMap, "cover_url", "CoverURL")
	}
	finalFilePath := filePath
	transcoded := false

	// 1. CONDITIONAL TRANSCODE: Convert ALAC (M4A) to FLAC when FORCE_FLAC is requested
	if strings.HasSuffix(strings.ToLower(finalFilePath), ".m4a") && strings.ToUpper(reqConvStrat) != "ORIGINAL" {
		if isLosslessCodec(finalFilePath) {
			targetFlacPath := strings.TrimSuffix(finalFilePath, filepath.Ext(finalFilePath)) + ".flac"
			var stderr bytes.Buffer
			cmd := exec.Command("ffmpeg", "-i", finalFilePath, "-c:a", "flac", "-y", targetFlacPath)
			cmd.Stderr = &stderr
			if err := cmd.Run(); err == nil {
				_ = os.Remove(finalFilePath)
				finalFilePath = targetFlacPath
				transcoded = true
				respMap["file_path"] = finalFilePath
				respMap["actual_extension"] = ".flac"
				respMap["actual_container"] = "FLAC"
				respMap["requires_container_conversion"] = false
			} else {
				log.Printf("[DownloadAsync] ALAC to FLAC transcode failed: %v, stderr: %s", err, stderr.String())
			}
		}
	}

	// 2. METADATA & COVER INJECTION + MISSING-ARTWORK FALLBACK
	// Direct .flac files are tagged natively by Rust; if cover art is missing (e.g. no cover_url or failed cover fetch),
	// fall back to Deezer/metadata lookup + FFmpeg cover injection.
	fileExt := filepath.Ext(finalFilePath)
	embedMeta, _ := reqMap["embed_metadata"].(bool)
	if embedMeta {
		isDirectFlac := !transcoded && strings.EqualFold(fileExt, ".flac")
		if isDirectFlac {
			if !hasEmbeddedCover(finalFilePath) {
				if coverURL == "" {
					coverURL = resolveFallbackCoverURL(ctx, respMap, reqMap)
				}
				if coverURL != "" {
					embedMetadataWithFFmpeg(finalFilePath, fileExt, coverURL, respMap, false)
				}
			}
		} else {
			if coverURL == "" && supportsCoverAttachment(fileExt) {
				coverURL = resolveFallbackCoverURL(ctx, respMap, reqMap)
			}
			embedMetadataWithFFmpeg(finalFilePath, fileExt, coverURL, respMap, true)
		}
	}

	// 3. MOVE TO FINAL DOWNLOAD DIRECTORY (isolated per itemID to avoid filename collisions)
	itemOutDir := filepath.Join(finalTargetDir, itemID)
	_ = os.MkdirAll(itemOutDir, 0755)
	baseName := filepath.Base(finalFilePath)
	absoluteDest := filepath.Join(itemOutDir, baseName)

	if err := os.Rename(finalFilePath, absoluteDest); err == nil {
		finalFilePath = absoluteDest
	} else {
		if copyErr := safeStreamCopy(finalFilePath, absoluteDest); copyErr == nil {
			_ = os.Remove(finalFilePath)
			finalFilePath = absoluteDest
		} else {
			updateStateFailed(itemID, fmt.Sprintf("Failed to relocate finalized file: %v", copyErr))
			return
		}
	}

	updateStateCompleted(itemID, finalFilePath)
}

func supportsCoverAttachment(fileExt string) bool {
	ext := strings.ToLower(strings.TrimSpace(fileExt))
	return ext == ".flac" || ext == ".m4a" || ext == ".mp3"
}

func downloadCoverTempFile(basePath, coverURL string) string {
	coverClient := &http.Client{Timeout: 15 * time.Second}
	for attempt := 0; attempt < 2; attempt++ {
		req, reqErr := http.NewRequest(http.MethodGet, coverURL, nil)
		if reqErr != nil {
			return ""
		}
		req.Header.Set("User-Agent", "Mornye/5.5.0")

		httpResp, httpErr := coverClient.Do(req)
		if httpErr != nil || httpResp == nil {
			log.Printf("[DownloadAsync] Cover art download attempt %d failed: %v", attempt+1, httpErr)
			continue
		}
		if httpResp.StatusCode != http.StatusOK {
			_ = httpResp.Body.Close()
			log.Printf("[DownloadAsync] Cover art download attempt %d returned HTTP %d", attempt+1, httpResp.StatusCode)
			continue
		}

		// Limit cover download to 24 MiB to stay bounded.
		data, readErr := io.ReadAll(io.LimitReader(httpResp.Body, 24<<20))
		_ = httpResp.Body.Close()
		if readErr != nil || len(data) == 0 {
			log.Printf("[DownloadAsync] Cover art read attempt %d failed: %v", attempt+1, readErr)
			continue
		}

		ext := ""
		ctype := http.DetectContentType(data)
		switch {
		case strings.Contains(ctype, "jpeg"):
			ext = ".jpg"
		case strings.Contains(ctype, "png"):
			ext = ".png"
		case strings.Contains(ctype, "webp"):
			ext = ".webp"
		case strings.Contains(ctype, "gif"):
			ext = ".gif"
		default:
			log.Printf("[DownloadAsync] Cover art download attempt %d returned non-image content-type %q", attempt+1, ctype)
			continue
		}
		tmpCoverPath := basePath + ".cover" + ext
		if writeErr := os.WriteFile(tmpCoverPath, data, 0600); writeErr != nil {
			log.Printf("[DownloadAsync] Failed to write temp cover file: %v", writeErr)
			return ""
		}
		return tmpCoverPath
	}
	return ""
}

func embedMetadataWithFFmpeg(finalFilePath, fileExt, coverURL string, respMap map[string]interface{}, includeTags bool) {
	tempOutPath := finalFilePath + ".temp_final" + fileExt
	baseArgs := []string{"-i", finalFilePath}
	var tempCoverPath string
	hasCover := false

	if coverURL != "" && supportsCoverAttachment(fileExt) {
		if tempCoverPath = downloadCoverTempFile(finalFilePath, coverURL); tempCoverPath != "" {
			baseArgs = append(baseArgs, "-i", tempCoverPath)
			hasCover = true
			defer func() { _ = os.Remove(tempCoverPath) }()
		}
	}

	if !hasCover && !includeTags {
		return
	}

	baseArgs = append(baseArgs, "-map", "0:a", "-map_metadata", "0")
	if hasCover {
		baseArgs = append(baseArgs, "-map", "1:v", "-disposition:v", "attached_pic", "-c:a", "copy", "-c:v", "mjpeg")
	} else {
		baseArgs = append(baseArgs, "-c:a", "copy")
	}

	if includeTags {
		addMeta := func(ffmpegKey string, keys ...string) {
			val := getStringAny(respMap, keys...)
			if strings.TrimSpace(val) != "" {
				baseArgs = append(baseArgs, "-metadata", fmt.Sprintf("%s=%s", ffmpegKey, val))
			}
		}
		addMetaNum := func(ffmpegKey string, keys ...string) {
			val := getFloatAny(respMap, keys...)
			if val > 0 {
				baseArgs = append(baseArgs, "-metadata", fmt.Sprintf("%s=%d", ffmpegKey, int(val)))
			}
		}

		addMeta("title", "title", "Title")
		addMeta("artist", "artist", "Artist")
		addMeta("album", "album", "Album")
		addMeta("album_artist", "album_artist", "AlbumArtist")
		addMeta("date", "release_date", "ReleaseDate")
		addMeta("genre", "genre", "Genre")
		addMeta("copyright", "copyright", "Copyright")
		addMeta("composer", "composer", "Composer")
		addMeta("comment", keyISRC, "ISRC")
		addMeta("lyrics", "lyrics_lrc")
		addMetaNum("track", "track_number", "TrackNumber")
		addMetaNum("disc", "disc_number", "DiscNumber")
	}

	if strings.EqualFold(fileExt, ".m4a") {
		baseArgs = append(baseArgs, "-f", "mp4")
	}
	baseArgs = append(baseArgs, "-y", tempOutPath)

	var ffmpegStderr bytes.Buffer
	embedCmd := exec.Command("ffmpeg", baseArgs...)
	embedCmd.Stderr = &ffmpegStderr

	if embedCmd.Run() == nil {
		_ = os.Remove(finalFilePath)
		_ = os.Rename(tempOutPath, finalFilePath)
	} else {
		log.Printf("[DownloadAsync] FFmpeg tagging failed: %s", ffmpegStderr.String())
		_ = os.Remove(tempOutPath)
		if hasCover && includeTags {
			// Retry metadata tags alone so an incompatible cover image never strips audio tags.
			embedMetadataWithFFmpeg(finalFilePath, fileExt, "", respMap, true)
		}
	}
}

// HandleDownloadByStrategy validates a v2 download request and schedules background execution.
func HandleDownloadByStrategy(w http.ResponseWriter, r *http.Request) {
	var reqMap map[string]interface{}
	if err := json.NewDecoder(r.Body).Decode(&reqMap); err != nil || reqMap == nil {
		writeJSONError(w, http.StatusBadRequest, errInvalidJSON, "Request body must be a valid JSON object")
		return
	}

	// Validate minimum track identification
	isrc, _ := reqMap[keyISRC].(string)
	trackName, _ := reqMap["track_name"].(string)
	artistName, _ := reqMap["artist_name"].(string)
	if strings.TrimSpace(isrc) == "" && (strings.TrimSpace(trackName) == "" || strings.TrimSpace(artistName) == "") {
		writeJSONError(w, http.StatusBadRequest, "Missing Parameters", "Either isrc or both track_name and artist_name are required")
		return
	}

	// Validate requested service is an enabled download provider if explicitly specified
	if service, ok := reqMap["service"].(string); ok && strings.TrimSpace(service) != "" {
		service = strings.TrimSpace(service)
		reqMap["service"] = service
		if installed, err := getInstalledExtensions(); err == nil && len(installed) > 0 {
			var found *backend.InstalledExtension
			for i := range installed {
				if strings.EqualFold(installed[i].ID, service) {
					found = &installed[i]
					reqMap["service"] = found.ID
					break
				}
			}
			if found == nil {
				writeJSONError(w, http.StatusBadRequest, "Invalid Provider", fmt.Sprintf("unknown provider '%s'", service))
				return
			}
			if !found.Enabled {
				writeJSONError(w, http.StatusBadRequest, "Provider Disabled", fmt.Sprintf("service '%s' is disabled", found.ID))
				return
			}
			if !found.HasDownloadProvider {
				writeJSONError(w, http.StatusBadRequest, "Invalid Provider", fmt.Sprintf("service '%s' is not a download_provider", found.ID))
				return
			}
		}
	}

	// Apply defaults for v2 download requests
	booleanDefaults := []string{"embed_metadata", "embed_lyrics", "use_fallback"}
	for _, key := range booleanDefaults {
		if _, exists := reqMap[key]; !exists {
			reqMap[key] = true
		}
	}
	reqMap["use_extensions"] = true

	// Item ID validation & allocation
	itemID, _ := reqMap[keyItemID].(string)
	itemID = strings.TrimSpace(itemID)
	if itemID == "" {
		itemID = fmt.Sprintf("dl-%d", time.Now().UnixMilli())
		reqMap[keyItemID] = itemID
	} else if !safeItemIDPattern.MatchString(itemID) {
		writeJSONError(w, http.StatusBadRequest, "Invalid Parameter", "item_id may only contain alphanumeric characters, '-', and '_'")
		return
	}

	if existingVal, exists := DownloadStates.Load(itemID); exists {
		existingStatus, _, _, _, _ := existingVal.(*DownloadState).Snapshot()
		if existingStatus == statusPreparing || existingStatus == statusDownloading || existingStatus == statusFinalizing {
			writeJSONError(w, http.StatusConflict, "Download Already Active", fmt.Sprintf("item '%s' is already in progress", itemID))
			return
		}
	}

	// Quality default
	if q, exists := reqMap["quality"]; !exists || strings.TrimSpace(fmt.Sprintf("%v", q)) == "" {
		reqMap["quality"] = qualityLossless
	}

	// Scrub user-supplied names before backend dispatch
	for _, f := range []string{"track_name", "artist_name", "album_name"} {
		if val, ok := reqMap[f].(string); ok && strings.TrimSpace(val) != "" {
			reqMap[f] = sanitizeMetadataString(val)
		}
	}

	reqConvStrat := ConversionStrategy
	if strat, ok := reqMap["conversion_strategy"].(string); ok && strat != "" {
		reqConvStrat = strings.TrimSpace(strat)
	}

	finalTargetDir := DefaultDownloadDir
	if absOutDir, absPathErr := filepath.Abs(DefaultDownloadDir); absPathErr == nil {
		finalTargetDir = absOutDir
	}

	stagingDir := filepath.Join(os.TempDir(), "mornye_staging", fmt.Sprintf("dl-%d-%d", time.Now().UnixMilli(), stagingCounter.Add(1)))

	ctx, cancel := context.WithCancel(context.Background())

	DownloadStates.Store(itemID, &DownloadState{
		ItemID:       itemID,
		Status:       statusPreparing,
		StagingDir:   stagingDir,
		CreatedAt:    time.Now(),
		LastAccessed: time.Now(),
		cancel:       cancel,
	})
	saveDownloadStates()

	go runAsyncDownload(ctx, itemID, stagingDir, reqMap, finalTargetDir, reqConvStrat)

	writeJSON(w, http.StatusAccepted, map[string]interface{}{
		"success": true,
		"itemId":  itemID,
		"status":  statusPreparing,
	})
}

func roundToOneDecimal(v float64) float64 {
	return math.Round(v*10) / 10
}

func collectPendingAuth() []backend.PendingAuthRequest {
	var list []backend.PendingAuthRequest
	for _, extID := range SignedSessionExtensions {
		req, err := getExtensionPendingAuth(extID)
		if err == nil && req != nil {
			list = append(list, *req)
		}
	}
	return list
}

// HandleGetDownloadProgress retrieves progress status and metrics for a single item.
func HandleGetDownloadProgress(w http.ResponseWriter, r *http.Request) {
	itemID := r.URL.Query().Get("itemId")
	if itemID == "" {
		itemID = r.URL.Query().Get(keyItemID)
	}
	if itemID == "" {
		writeJSONError(w, http.StatusBadRequest, "Missing Parameter", "itemId is required")
		return
	}

	multi, _ := backend.GetAllDownloadProgress()

	val, existsLocal := DownloadStates.Load(itemID)
	var backendItem *backend.ProgressItem
	if multi != nil && multi.Items != nil {
		if item, ok := multi.Items[itemID]; ok {
			backendItem = &item
		}
	}

	if !existsLocal && backendItem == nil {
		writeJSONError(w, http.StatusNotFound, "Not Found", "item not found")
		return
	}

	resMap := map[string]interface{}{
		keyItemID:        itemID,
		"status":         statusPreparing,
		"progress":       0.0,
		"bytes_received": int64(0),
		"bytes_total":    int64(0),
		"speed_mbps":     0.0,
		"is_downloading": false,
	}

	var localStatus string
	if existsLocal {
		var localErr string
		localStatus, localErr, _, _, _ = val.(*DownloadState).Snapshot()
		resMap["status"] = localStatus
		if localErr != "" {
			resMap["error"] = localErr
		}
		if localStatus == statusCompleted || localStatus == statusFinalizing {
			resMap["progress"] = 100.0
		}
	}

	if backendItem != nil {
		resMap["is_downloading"] = backendItem.IsDownloading
		resMap["bytes_received"] = backendItem.BytesReceived
		resMap["bytes_total"] = backendItem.BytesTotal
		resMap["speed_mbps"] = roundToOneDecimal(backendItem.SpeedMbps)
		if backendItem.Stage != "" {
			resMap["stage"] = backendItem.Stage
		}
		if !existsLocal || localStatus == statusPreparing || localStatus == statusDownloading {
			resMap["status"] = backendItem.Status
			resMap["progress"] = roundToOneDecimal(backendItem.Progress * 100)
		}
	}

	if authList := collectPendingAuth(); len(authList) > 0 {
		resMap["pending_auth"] = authList
	}

	writeJSON(w, http.StatusOK, resMap)
}

// HandleGetAllDownloadProgressDelta retrieves delta updates since a sequence number.
func HandleGetAllDownloadProgressDelta(w http.ResponseWriter, r *http.Request) {
	sinceStr := r.URL.Query().Get("since")
	var sinceSeq int64
	if sinceStr != "" {
		_, _ = fmt.Sscanf(sinceStr, "%d", &sinceSeq)
	}

	delta := backend.GetDownloadProgressDelta(sinceSeq)
	if len(delta.Items) > 0 {
		normalized := make(map[string]backend.ProgressItem, len(delta.Items))
		for id, item := range delta.Items {
			item.SpeedMbps = roundToOneDecimal(item.SpeedMbps)
			if val, ok := DownloadStates.Load(id); ok {
				localStatus, _, _, _, _ := val.(*DownloadState).Snapshot()
				item.Status = localStatus
				if localStatus == statusCompleted || localStatus == statusFinalizing {
					item.Progress = 100.0
				} else {
					item.Progress = roundToOneDecimal(item.Progress * 100)
				}
			} else {
				item.Progress = roundToOneDecimal(item.Progress * 100)
			}
			normalized[id] = item
		}
		delta.Items = normalized
	}

	writeJSON(w, http.StatusOK, delta)
}

// HandleClearItemProgress removes progress details for a finished item.
func HandleClearItemProgress(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ItemID string `json:"itemId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ItemID == "" {
		writeJSONError(w, http.StatusBadRequest, errInvalidJSON, "itemId is required")
		return
	}
	_ = backend.ClearItemProgress(req.ItemID)
	DownloadStates.Delete(req.ItemID)
	saveDownloadStates()
	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true})
}

// HandleCancelDownload cancels an ongoing download.
func HandleCancelDownload(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ItemID string `json:"itemId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ItemID == "" {
		writeJSONError(w, http.StatusBadRequest, errInvalidJSON, "itemId is required")
		return
	}
	if val, ok := DownloadStates.Load(req.ItemID); ok {
		val.(*DownloadState).Cancel()
	}
	_ = backend.CancelDownload(req.ItemID)
	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true})
}

// HandleGetLyrics retrieves lyrics for a track.
func HandleGetLyrics(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SpotifyID  string `json:"spotifyId"`
		TrackName  string `json:"trackName"`
		ArtistName string `json:"artistName"`
		DurationMs int64  `json:"durationMs"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, errInvalidJSON, err.Error())
		return
	}
	result, err := backend.GetLyricsLRCWithSource(r.Context(), req.SpotifyID, req.TrackName, req.ArtistName, req.DurationMs)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, errInternalError, err.Error())
		return
	}
	writeRawJSON(w, result)
}

// HandleCustomSearch triggers customSearchWithExtension in the backend.
func HandleCustomSearch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Service string          `json:"service"`
		Query   string          `json:"query"`
		Options json.RawMessage `json:"options"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Service == "" || req.Query == "" {
		writeJSONError(w, http.StatusBadRequest, errInvalidJSON, "service and query are required")
		return
	}
	result, err := backend.CustomSearchWithExtension(r.Context(), req.Service, req.Query, string(req.Options))
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Search Failed", err.Error())
		return
	}
	writeRawJSON(w, result)
}

// HandleCheckAvailability resolves cross-platform links for a Spotify ID and/or ISRC.
func HandleCheckAvailability(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SpotifyID string `json:"spotifyId"`
		ISRC      string `json:"isrc"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, errInvalidJSON, err.Error())
		return
	}
	if strings.TrimSpace(req.SpotifyID) == "" && strings.TrimSpace(req.ISRC) == "" {
		writeJSONError(w, http.StatusBadRequest, "Missing Parameters", "spotifyId or isrc is required")
		return
	}
	result, err := backend.GetTrackPlatformLinks(r.Context(), req.SpotifyID, req.ISRC)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, errInternalError, err.Error())
		return
	}
	writeRawJSON(w, result)
}

// HandleResolveID converts a Spotify Track/Album ID to a Deezer equivalent ID.
func HandleResolveID(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ResourceType string `json:"resourceType"`
		SpotifyID    string `json:"spotifyId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ResourceType == "" || req.SpotifyID == "" {
		writeJSONError(w, http.StatusBadRequest, errInvalidJSON, "resourceType and spotifyId are required")
		return
	}
	result, err := backend.ConvertSpotifyToDeezer(r.Context(), req.ResourceType, req.SpotifyID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, errInternalError, err.Error())
		return
	}
	writeRawJSON(w, result)
}

// HandleGetProviderMetadata fetches resource metadata from any supported provider.
func HandleGetProviderMetadata(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ProviderID   string `json:"providerId"`
		ResourceType string `json:"resourceType"`
		ResourceID   string `json:"resourceId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ProviderID == "" || req.ResourceType == "" || req.ResourceID == "" {
		writeJSONError(w, http.StatusBadRequest, errInvalidJSON, "providerId, resourceType and resourceId are required")
		return
	}
	result, err := backend.GetProviderMetadata(r.Context(), req.ProviderID, req.ResourceType, req.ResourceID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, errInternalError, err.Error())
		return
	}
	writeRawJSON(w, result)
}

// HandleResolveURL resolves a music platform URL via installed extension URL handlers.
func HandleResolveURL(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.URL) == "" {
		writeJSONError(w, http.StatusBadRequest, errInvalidJSON, "url is required")
		return
	}
	result, err := backend.HandleURLWithExtension(r.Context(), req.URL)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, errInternalError, err.Error())
		return
	}
	writeRawJSON(w, result)
}

// HandleDownloadFile streams the completed download file to the client and deletes it from disk.
func HandleDownloadFile(w http.ResponseWriter, r *http.Request) {
	itemID := r.URL.Query().Get("itemId")
	if itemID == "" {
		itemID = r.URL.Query().Get(keyItemID)
	}
	if itemID == "" {
		writeJSONError(w, http.StatusBadRequest, "Missing Parameter", "itemId is required")
		return
	}

	val, exists := DownloadStates.Load(itemID)
	if !exists {
		writeJSONError(w, http.StatusNotFound, "Not Found", "item not found")
		return
	}

	localStatus, localErr, localFilePath, _, _ := val.(*DownloadState).Snapshot()
	if localStatus != statusCompleted {
		if localStatus == statusFailed {
			writeJSONError(w, http.StatusGone, "Download Failed", localErr)
		} else {
			writeJSONError(w, http.StatusConflict, "Download In Progress", "file is not ready yet")
		}
		return
	}

	safePath, err := SafePath(localFilePath)
	if err != nil {
		writeJSONError(w, http.StatusForbidden, "Security Error", err.Error())
		return
	}

	if _, err := os.Stat(safePath); os.IsNotExist(err) {
		writeJSONError(w, http.StatusNotFound, "Not Found", "file does not exist on disk")
		return
	}

	baseName := filepath.Base(safePath)
	if cd := mime.FormatMediaType("attachment", map[string]string{"filename": baseName}); cd != "" {
		w.Header().Set("Content-Disposition", cd)
	} else {
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, strings.ReplaceAll(baseName, `"`, "_")))
	}
	w.Header().Set("Content-Type", "application/octet-stream")

	http.ServeFile(w, r, safePath)

	if r.Method != http.MethodHead {
		log.Printf("[DownloadFile] Completed stream delivery for %s. Deleting from disk.", itemID)
		_ = os.Remove(safePath)
		if parentDir := filepath.Dir(safePath); filepath.Base(parentDir) == itemID {
			_ = os.Remove(parentDir)
		}
		DownloadStates.Delete(itemID)
		saveDownloadStates()
	}
}

func hasEmbeddedCover(filePath string) bool {
	if filePath == "" {
		return false
	}
	cmd := exec.Command("ffprobe", "-v", "error", "-select_streams", "v", "-show_entries", "stream=index", "-of", "csv=p=0", filePath)
	output, err := cmd.Output()
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(output)) != ""
}

func splitArtistTokens(s string) []string {
	f := func(r rune) bool {
		return r == ',' || r == ';' || r == '&' || r == '/'
	}
	parts := strings.FieldsFunc(strings.ToLower(s), f)
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func artistNamesMatch(wantArtist, candArtist string) bool {
	if wantArtist == "" {
		return true
	}
	if candArtist == "" {
		return false
	}
	if strings.Contains(candArtist, wantArtist) || strings.Contains(wantArtist, candArtist) {
		return true
	}
	wantTokens := splitArtistTokens(wantArtist)
	candTokens := splitArtistTokens(candArtist)
	for _, wt := range wantTokens {
		for _, ct := range candTokens {
			if wt == ct {
				return true
			}
		}
	}
	return false
}

func firstCoverFromSearch(ctx context.Context, isrc, trackName, artistName string) string {
	query := strings.TrimSpace(trackName + " " + artistName)
	if query == "" {
		return ""
	}
	wantTrack := strings.ToLower(strings.TrimSpace(trackName))
	wantArtist := strings.ToLower(strings.TrimSpace(artistName))
	wantISRC := strings.ToUpper(strings.TrimSpace(isrc))

	for _, providerID := range []string{"deezer", "apple-music"} {
		raw, err := customSearchExtension(ctx, providerID, query, `{"type":"track","limit":5}`)
		if err != nil || strings.TrimSpace(raw) == "" {
			continue
		}
		var tracks []map[string]interface{}
		if unmarshalErr := json.Unmarshal([]byte(raw), &tracks); unmarshalErr != nil {
			continue
		}
		for _, tr := range tracks {
			cover := getStringAny(tr, "cover_url", "images")
			if cover == "" {
				continue
			}
			if wantISRC != "" {
				candISRC := strings.ToUpper(strings.TrimSpace(getStringAny(tr, keyISRC)))
				if candISRC != "" && candISRC == wantISRC {
					return cover
				}
			}
			candName := strings.ToLower(strings.TrimSpace(getStringAny(tr, "name", "title")))
			candArtist := strings.ToLower(strings.TrimSpace(getStringAny(tr, "artists", "artist")))
			if wantTrack != "" && candName != "" && (strings.Contains(candName, wantTrack) || strings.Contains(wantTrack, candName)) {
				if artistNamesMatch(wantArtist, candArtist) {
					return cover
				}
			}
		}
	}
	return ""
}

func resolveFallbackCoverURL(ctx context.Context, respMap, reqMap map[string]interface{}) string {
	lookupCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	isrc := strings.TrimSpace(getStringAny(respMap, keyISRC, "ISRC"))
	if isrc == "" {
		isrc = strings.TrimSpace(getStringAny(reqMap, keyISRC, "ISRC"))
	}
	itemID := getStringAny(reqMap, keyItemID)

	if isrc != "" {
		if rawMeta, err := searchDeezerByISRC(lookupCtx, isrc, itemID); err == nil {
			var meta map[string]interface{}
			if json.Unmarshal([]byte(rawMeta), &meta) == nil {
				if cover := strings.TrimSpace(getStringAny(meta, "cover_url", "images")); cover != "" {
					return cover
				}
			}
		}
	}

	trackName := strings.TrimSpace(getStringAny(respMap, "title", "Title"))
	if trackName == "" {
		trackName = strings.TrimSpace(getStringAny(reqMap, "track_name"))
	}
	artistName := strings.TrimSpace(getStringAny(respMap, "artist", "Artist"))
	if artistName == "" {
		artistName = strings.TrimSpace(getStringAny(reqMap, "artist_name"))
	}
	return firstCoverFromSearch(lookupCtx, isrc, trackName, artistName)
}

func enrichRequestMetadataFromISRC(ctx context.Context, reqMap map[string]interface{}) {
	if reqMap == nil {
		return
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	isrc := strings.TrimSpace(getStringAny(reqMap, keyISRC))
	tName := strings.TrimSpace(getStringAny(reqMap, "track_name"))
	aName := strings.TrimSpace(getStringAny(reqMap, "artist_name"))
	albName := strings.TrimSpace(getStringAny(reqMap, "album_name"))
	coverURL := strings.TrimSpace(getStringAny(reqMap, "cover_url", "CoverURL"))

	if isrc != "" && (tName == "" || aName == "" || albName == "" || coverURL == "") {
		itemID := getStringAny(reqMap, keyItemID)
		if rawMeta, err := searchDeezerByISRC(lookupCtx, isrc, itemID); err == nil {
			var meta map[string]interface{}
			if json.Unmarshal([]byte(rawMeta), &meta) == nil {
				if tName == "" {
					if val, ok := meta["name"].(string); ok && strings.TrimSpace(val) != "" {
						tName = sanitizeMetadataString(val)
						reqMap["track_name"] = tName
					}
				}
				if aName == "" {
					if val, ok := meta["artists"].(string); ok && strings.TrimSpace(val) != "" {
						aName = sanitizeMetadataString(val)
						reqMap["artist_name"] = aName
					}
				}
				if albName == "" {
					if val, ok := meta["album_name"].(string); ok && strings.TrimSpace(val) != "" {
						reqMap["album_name"] = sanitizeMetadataString(val)
					}
				}
				if coverURL == "" {
					if val := strings.TrimSpace(getStringAny(meta, "cover_url", "images")); val != "" {
						coverURL = val
						reqMap["cover_url"] = coverURL
					}
				}
			}
		}
	}

	if coverURL == "" {
		embedMeta, hasEmbedFlag := reqMap["embed_metadata"].(bool)
		if !hasEmbedFlag || embedMeta {
			if foundCover := firstCoverFromSearch(lookupCtx, isrc, tName, aName); foundCover != "" {
				reqMap["cover_url"] = foundCover
			}
		}
	}
}

var winIllegalFilenameChars = regexp.MustCompile(`[<>:"/\\|?*]`)

func sanitizeMetadataString(s string) string {
	cleaned := winIllegalFilenameChars.ReplaceAllString(s, " ")
	return strings.Join(strings.Fields(cleaned), " ")
}

func isLosslessCodec(filePath string) bool {
	if filePath == "" {
		return false
	}

	cmd := exec.Command("ffprobe", "-v", "error", "-select_streams", "a:0", "-show_entries", "stream=codec_name", "-of", "default=noprint_wrappers=1:nokey=1", filePath)
	output, err := cmd.Output()
	if err != nil {
		log.Printf("[LosslessCheck] ffprobe verification failed for %s: %v", filePath, err)
		return false
	}

	codec := strings.TrimSpace(strings.ToLower(string(output)))
	return codec == "flac" || codec == "alac" || codec == "wav" || codec == "aiff" || strings.Contains(codec, "pcm")
}

func safeStreamCopy(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

func getStringAny(m map[string]interface{}, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

func getFloatAny(m map[string]interface{}, keys ...string) float64 {
	for _, k := range keys {
		if v, ok := m[k].(float64); ok {
			return v
		}
		if v, ok := m[k].(int); ok {
			return float64(v)
		}
	}
	return 0
}

func isLosslessRequest(q string) bool {
	upper := strings.ToUpper(strings.TrimSpace(q))
	return upper == qualityLossless || upper == "HI_RES" || upper == "HI_RES_LOSSLESS"
}

// AuthCallbackRequest represents the JSON request body for authentication callbacks.
type AuthCallbackRequest struct {
	URL   string `json:"url,omitempty"`
	Grant string `json:"grant,omitempty"`
	Code  string `json:"code,omitempty"`
	State string `json:"state,omitempty"`
}

func extractURLState(rawURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	q := parsed.Query()
	if s := q.Get("state"); s != "" {
		return s
	}
	if cb := q.Get("cb"); cb != "" {
		if cbParsed, cbErr := url.Parse(cb); cbErr == nil {
			return cbParsed.Query().Get("state")
		}
	}
	return ""
}

func knownAuthExtensionIDs() []string {
	seen := make(map[string]struct{}, len(SignedSessionExtensions))
	var ids []string
	if installed, err := getInstalledExtensions(); err == nil && len(installed) > 0 {
		for _, ext := range installed {
			if ext.ID == "" || !ext.Enabled {
				continue
			}
			if _, ok := seen[ext.ID]; !ok {
				seen[ext.ID] = struct{}{}
				ids = append(ids, ext.ID)
			}
		}
	}
	for _, extID := range SignedSessionExtensions {
		if _, ok := seen[extID]; !ok {
			seen[extID] = struct{}{}
			ids = append(ids, extID)
		}
	}
	return ids
}

func resolveExtensionForAuthState(stateParam string) string {
	if stateParam == "" {
		return ""
	}
	candidateIDs := knownAuthExtensionIDs()
	for _, extID := range candidateIDs {
		req, err := getExtensionPendingAuth(extID)
		if err != nil || req == nil {
			continue
		}
		if extractURLState(req.CallbackURL) == stateParam || extractURLState(req.AuthURL) == stateParam {
			if req.ExtensionID != "" {
				return req.ExtensionID
			}
			return extID
		}
	}
	for _, extID := range candidateIDs {
		if strings.EqualFold(extID, stateParam) {
			return extID
		}
	}
	return ""
}

// HandleAuthCallback handles Mornye signed-session grants and OAuth callback URLs.
func HandleAuthCallback(w http.ResponseWriter, r *http.Request) {
	var reqBody AuthCallbackRequest
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "application/json") && r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&reqBody)
	}

	grant := r.URL.Query().Get("grant")
	isOAuth := false
	if grant == "" {
		if code := r.URL.Query().Get("code"); code != "" {
			grant = code
			isOAuth = true
		}
	}
	if grant == "" && reqBody.Grant != "" {
		grant = reqBody.Grant
	}
	if grant == "" && reqBody.Code != "" {
		grant = reqBody.Code
		isOAuth = true
	}

	stateParam := r.URL.Query().Get("state")
	if stateParam == "" {
		stateParam = reqBody.State
	}

	inputURL := r.URL.Query().Get("url")
	if inputURL == "" {
		inputURL = reqBody.URL
	}

	var rawMornyeURL string
	if inputURL != "" {
		u := strings.TrimSpace(inputURL)
		if strings.HasPrefix(strings.ToLower(u), "mornye://") {
			rawMornyeURL = u
		} else if !strings.Contains(u, "://") {
			if strings.Contains(u, "?") {
				u = "mornye://session-grant" + u
			} else {
				u = "mornye://session-grant?" + u
			}
		}
		if parsedPaste, err := url.Parse(u); err == nil {
			host := strings.ToLower(parsedPaste.Host)
			if host == "callback" || host == "spotify-callback" {
				isOAuth = true
			}
			q := parsedPaste.Query()
			if g := q.Get("grant"); g != "" {
				grant = g
				isOAuth = false
			} else if c := q.Get("code"); c != "" {
				grant = c
				isOAuth = true
			}
			if s := q.Get("state"); s != "" {
				stateParam = s
			}
		}
		if grant == "" {
			cleaned := strings.TrimSpace(inputURL)
			if strings.HasPrefix(cleaned, "grant=") {
				grant = strings.TrimPrefix(cleaned, "grant=")
			} else if strings.HasPrefix(cleaned, "code=") {
				grant = strings.TrimPrefix(cleaned, "code=")
				isOAuth = true
			} else if cleaned != "" && !strings.Contains(cleaned, "://") && !strings.Contains(cleaned, "=") {
				grant = cleaned
			}
		}
	}

	stateParam = strings.TrimSpace(stateParam)
	if grant == "" || stateParam == "" {
		writeJSONError(w, http.StatusBadRequest, "Missing Parameters", "Both grant/code and state (extension ID or challenge state) are required.")
		return
	}

	resolvedExtID := resolveExtensionForAuthState(stateParam)

	var authErr error
	if isOAuth {
		callbackURL := rawMornyeURL
		if callbackURL == "" {
			callbackURL = fmt.Sprintf("mornye://callback?code=%s&state=%s", url.PathEscape(grant), url.PathEscape(stateParam))
		}
		queued, err := queueCallbackURL(callbackURL)
		if err != nil {
			authErr = err
		} else if !queued {
			writeJSONError(w, http.StatusBadRequest, "Invalid Callback", "Callback URL was rejected or already queued")
			return
		} else {
			authErr = processPendingCallbacks()
		}
	} else if resolvedExtID != "" {
		authErr = completeSessionGrant(resolvedExtID, grant)
	} else if rawMornyeURL != "" {
		queued, err := queueCallbackURL(rawMornyeURL)
		if err != nil {
			authErr = err
		} else if !queued {
			writeJSONError(w, http.StatusBadRequest, "Invalid Callback", "Session-grant URL was rejected or already queued")
			return
		} else {
			authErr = processPendingCallbacks()
		}
	} else {
		writeJSONError(w, http.StatusBadRequest, "Invalid State", fmt.Sprintf("No active verification challenge or extension found for state '%s'", stateParam))
		return
	}

	targetLabel := resolvedExtID
	if targetLabel == "" {
		targetLabel = stateParam
	}

	if authErr != nil {
		log.Printf("[Authentication Failed] Extension '%s' authentication failed: %v", targetLabel, authErr)
		writeJSONError(w, http.StatusInternalServerError, "Authentication Failed", authErr.Error())
		return
	}

	log.Printf("[Authentication Success] Extension '%s' successfully authenticated and session keys registered.", targetLabel)
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
		"message": fmt.Sprintf("Successfully verified and loaded session keys for extension '%s'.", targetLabel),
	})
}
