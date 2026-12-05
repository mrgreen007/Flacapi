package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sabuj.in/flacapi/internal/backend"
)

func TestSafePath(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "flacapi-test")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	originalDataDir := DataDir
	defer func() { DataDir = originalDataDir }()

	DataDir = tempDir

	p, err := SafePath("song.flac")
	if err != nil {
		t.Errorf("Unexpected error for valid relative path: %v", err)
	}
	expected := filepath.Join(tempDir, "song.flac")
	absP, _ := filepath.Abs(p)
	absExpected, _ := filepath.Abs(expected)
	if absP != absExpected {
		t.Errorf("Expected path %s, got %s", absExpected, absP)
	}

	p2, err := SafePath(filepath.Join(tempDir, "subdir", "song.flac"))
	if err != nil {
		t.Errorf("Unexpected error for valid absolute path: %v", err)
	}
	expected2 := filepath.Join(tempDir, "subdir", "song.flac")
	absP2, _ := filepath.Abs(p2)
	absExpected2, _ := filepath.Abs(expected2)
	if absP2 != absExpected2 {
		t.Errorf("Expected path %s, got %s", absExpected2, absP2)
	}

	_, err = SafePath("../outside.flac")
	if err == nil {
		t.Error("Expected error for relative path traversal, but got none")
	}

	_, err = SafePath(filepath.Join(tempDir, "..", "outside.flac"))
	if err == nil {
		t.Error("Expected error for absolute path traversal, but got none")
	}
}

func TestHandleDownloadByStrategyValidation(t *testing.T) {
	origInstalled := getInstalledExtensions
	defer func() { getInstalledExtensions = origInstalled }()

	getInstalledExtensions = func() ([]backend.InstalledExtension, error) {
		return []backend.InstalledExtension{
			{ID: "apple-music", Enabled: true, HasMetadataProvider: true, HasLyricsProvider: true, HasDownloadProvider: false},
			{ID: "tidal-web", Enabled: true, HasMetadataProvider: true, HasDownloadProvider: true},
			{ID: "deezer", Enabled: false, HasMetadataProvider: true, HasDownloadProvider: true},
		}, nil
	}

	// 1. Missing track identification
	{
		req := httptest.NewRequest(http.MethodPost, "/api/v1/download/strategy", bytes.NewBufferString(`{"quality":"LOSSLESS"}`))
		w := httptest.NewRecorder()
		HandleDownloadByStrategy(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("Expected 400 for missing track fields, got %d", w.Code)
		}
	}

	// 2. Non-download provider rejected cleanly in v2
	{
		body := `{"track_name":"Test","artist_name":"Artist","service":"apple-music"}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/download/strategy", bytes.NewBufferString(body))
		w := httptest.NewRecorder()
		HandleDownloadByStrategy(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("Expected 400 for non-download service apple-music, got %d", w.Code)
		}
	}

	// 3. Unknown and disabled providers rejected cleanly in v2
	{
		body := `{"track_name":"Test","artist_name":"Artist","service":"pandora"}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/download/strategy", bytes.NewBufferString(body))
		w := httptest.NewRecorder()
		HandleDownloadByStrategy(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("Expected 400 for unknown service pandora, got %d", w.Code)
		}
	}
	{
		body := `{"track_name":"Test","artist_name":"Artist","service":"deezer"}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/download/strategy", bytes.NewBufferString(body))
		w := httptest.NewRecorder()
		HandleDownloadByStrategy(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("Expected 400 for disabled service deezer, got %d", w.Code)
		}
	}

	// 4. Path-traversal item_id rejected and duplicate active item_id rejected with 409
	{
		body := `{"track_name":"Test","artist_name":"Artist","item_id":"../../evil"}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/download/strategy", bytes.NewBufferString(body))
		w := httptest.NewRecorder()
		HandleDownloadByStrategy(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("Expected 400 for unsafe item_id, got %d", w.Code)
		}
	}
	{
		DownloadStates.Store("active-dup-item", &DownloadState{ItemID: "active-dup-item", Status: statusDownloading})
		defer DownloadStates.Delete("active-dup-item")
		body := `{"track_name":"Test","artist_name":"Artist","item_id":"active-dup-item"}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/download/strategy", bytes.NewBufferString(body))
		w := httptest.NewRecorder()
		HandleDownloadByStrategy(w, req)
		if w.Code != http.StatusConflict {
			t.Errorf("Expected 409 for duplicate active item_id, got %d", w.Code)
		}
	}
}

func TestHandleGetDownloadProgressLocalState(t *testing.T) {
	itemID := "test-progress-item"
	DownloadStates.Store(itemID, &DownloadState{
		ItemID:    itemID,
		Status:    statusFinalizing,
		CreatedAt: time.Now(),
	})
	defer DownloadStates.Delete(itemID)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/download/progress?itemId="+itemID, nil)
	w := httptest.NewRecorder()

	HandleGetDownloadProgress(w, req)

	resp := w.Result()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("Expected status 200, got %d", resp.StatusCode)
	}

	var res map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		t.Fatalf("Failed to decode response: %v", err)
	}

	if res["item_id"] != itemID {
		t.Errorf("Expected item_id %s, got %v", itemID, res["item_id"])
	}
	if res["status"] != statusFinalizing {
		t.Errorf("Expected status 'finalizing', got %v", res["status"])
	}
	if res["progress"] != 100.0 {
		t.Errorf("Expected progress 100.0, got %v", res["progress"])
	}
}

func TestHandleProgressDeltaWithSimulatedBackendEvents(t *testing.T) {
	itemID := "test-norm-item"
	failedID := "test-failed-item"
	DownloadStates.Store(itemID, &DownloadState{
		ItemID: itemID,
		Status: statusDownloading,
	})
	DownloadStates.Store(failedID, &DownloadState{
		ItemID: failedID,
		Status: statusFailed,
	})
	defer DownloadStates.Delete(itemID)
	defer DownloadStates.Delete(failedID)

	backend.ApplyProgressDeltaForTest(backend.ProgressDelta{
		Seq:   42,
		Reset: true,
		Items: map[string]backend.ProgressItem{
			itemID: {
				ItemID:        itemID,
				BytesReceived: 455342,
				BytesTotal:    1000000,
				Progress:      0.455342,
				SpeedMbps:     2.436,
				IsDownloading: true,
				Status:        statusDownloading,
			},
			failedID: {
				ItemID:   failedID,
				Progress: 0.0,
				Status:   statusFailed,
			},
		},
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/download/progress/delta?since=0", nil)
	w := httptest.NewRecorder()
	HandleGetAllDownloadProgressDelta(w, req)

	resp := w.Result()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /progress/delta failed: %d", resp.StatusCode)
	}

	var res struct {
		Seq   int64                             `json:"seq"`
		Items map[string]map[string]interface{} `json:"items"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		t.Fatalf("decode delta: %v", err)
	}

	item, exists := res.Items[itemID]
	if !exists {
		t.Fatalf("GET /progress/delta: item %s not found in response", itemID)
	}
	if p, ok := item["progress"].(float64); !ok || p != 45.5 {
		t.Errorf("GET /progress/delta: expected progress 45.5, got %v", item["progress"])
	}
	if sp, ok := item["speed_mbps"].(float64); !ok || sp != 2.4 {
		t.Errorf("GET /progress/delta: expected speed_mbps 2.4, got %v", item["speed_mbps"])
	}
	if br, ok := item["bytes_received"].(float64); !ok || br != 455342 {
		t.Errorf("GET /progress/delta: expected bytes_received 455342, got %v", item["bytes_received"])
	}
	if failedItem, ok := res.Items[failedID]; !ok || failedItem["progress"] != 0.0 {
		t.Errorf("GET /progress/delta: failed item should stay at progress 0, got %+v", failedItem)
	}
}

func TestHandleAuthCallbackSessionGrantNonce(t *testing.T) {
	origInstalled := getInstalledExtensions
	origPending := getExtensionPendingAuth
	origComplete := completeSessionGrant
	defer func() {
		getInstalledExtensions = origInstalled
		getExtensionPendingAuth = origPending
		completeSessionGrant = origComplete
	}()

	nonce := "random_32byte_nonce_AbCdEf12345"
	getInstalledExtensions = func() ([]backend.InstalledExtension, error) {
		return []backend.InstalledExtension{{ID: "tidal-web", Enabled: true}}, nil
	}
	getExtensionPendingAuth = func(extID string) (*backend.PendingAuthRequest, error) {
		if extID == "tidal-web" {
			return &backend.PendingAuthRequest{
				ExtensionID: "tidal-web",
				AuthURL:     "https://api.zarz.moe/v2/challenge?id=ch1&cb=mornye%3A%2F%2Fsession-grant%3Fcb_version%3Dv2grant%26state%3D" + nonce,
				CallbackURL: "mornye://session-grant?state=" + nonce,
			}, nil
		}
		return nil, nil
	}

	var gotExtID, gotGrant string
	completeSessionGrant = func(extID, grant string) error {
		gotExtID = extID
		gotGrant = grant
		return nil
	}

	body := `{"url":"mornye://session-grant?cb_version=v2grant&state=` + nonce + `&grant=gr_secret_token"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/callback", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	HandleAuthCallback(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 for nonce grant, got %d (%s)", w.Code, w.Body.String())
	}
	if gotExtID != "tidal-web" || gotGrant != "gr_secret_token" {
		t.Fatalf("expected CompleteExtensionSessionGrant(tidal-web, gr_secret_token), got (%q, %q)", gotExtID, gotGrant)
	}
}

func TestValidationHandlers(t *testing.T) {
	cases := []struct {
		name    string
		method  string
		target  string
		body    string
		handler http.HandlerFunc
	}{
		{"availability missing ids", http.MethodPost, "/api/v1/catalog/availability", `{}`, HandleCheckAvailability},
		{"resolve-url missing url", http.MethodPost, "/api/v1/catalog/resolve-url", `{}`, HandleResolveURL},
		{"auth callback missing params", http.MethodGet, "/api/v1/auth/callback?url=mornye://session-grant?state=tidal-web", "", HandleAuthCallback},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.target, bytes.NewBufferString(tc.body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			tc.handler(w, req)
			if w.Code != http.StatusBadRequest {
				t.Errorf("%s: expected 400, got %d (%s)", tc.name, w.Code, w.Body.String())
			}
		})
	}
}

func TestDownloadStatesPersistence(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "flacapi-persist-test")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	originalDataDir := DataDir
	defer func() { DataDir = originalDataDir }()
	DataDir = tempDir

	DownloadStates.Range(func(key, value interface{}) bool {
		DownloadStates.Delete(key)
		return true
	})

	now := time.Now().Round(time.Second)

	DownloadStates.Store("item-completed", &DownloadState{
		ItemID:       "item-completed",
		Status:       statusCompleted,
		FilePath:     filepath.Join(tempDir, "song.m4a"),
		CreatedAt:    now,
		LastAccessed: now,
	})
	DownloadStates.Store("item-failed", &DownloadState{
		ItemID:       "item-failed",
		Status:       statusFailed,
		Error:        "some download error",
		CreatedAt:    now,
		LastAccessed: now,
	})
	DownloadStates.Store("item-active", &DownloadState{
		ItemID:       "item-active",
		Status:       statusDownloading,
		CreatedAt:    now,
		LastAccessed: now,
	})

	saveDownloadStates()

	filePath := filepath.Join(tempDir, "download_states.json")
	if _, err := os.Stat(filePath); os.IsNotExist(err) {
		t.Fatalf("download_states.json was not created on disk")
	}

	DownloadStates.Range(func(key, value interface{}) bool {
		DownloadStates.Delete(key)
		return true
	})

	LoadDownloadStates()

	if val, ok := DownloadStates.Load("item-completed"); !ok {
		t.Error("Failed to restore completed task")
	} else {
		s := val.(*DownloadState)
		if s.Status != statusCompleted || s.FilePath != filepath.Join(tempDir, "song.m4a") {
			t.Errorf("Completed task restored incorrectly: %+v", s)
		}
	}

	if val, ok := DownloadStates.Load("item-failed"); !ok {
		t.Error("Failed to restore failed task")
	} else {
		s := val.(*DownloadState)
		if s.Status != statusFailed || s.Error != "some download error" {
			t.Errorf("Failed task restored incorrectly: %+v", s)
		}
	}

	if val, ok := DownloadStates.Load("item-active"); !ok {
		t.Error("Failed to restore active task")
	} else {
		s := val.(*DownloadState)
		if s.Status != statusFailed || !strings.Contains(s.Error, "interrupted") {
			t.Errorf("Active task was not correctly marked as failed: %+v", s)
		}
	}
}

func TestCoverURLEnrichmentFallback(t *testing.T) {
	origISRC := searchDeezerByISRC
	origSearch := customSearchExtension
	defer func() {
		searchDeezerByISRC = origISRC
		customSearchExtension = origSearch
	}()

	// 1. Even when track_name and artist_name are provided, ISRC populates missing cover_url.
	searchDeezerByISRC = func(_ context.Context, isrc, _ string) (string, error) {
		if isrc == "INUM72501449" {
			return `{"name":"KALYANI","artists":"ARJN","images":"https://cdn.example/kalyani.jpg"}`, nil
		}
		return "", fmt.Errorf("not found")
	}
	customSearchExtension = func(_ context.Context, _, _, _ string) (string, error) {
		return "[]", nil
	}

	reqMap := map[string]interface{}{
		"isrc":        "INUM72501449",
		"track_name":  "KALYANI",
		"artist_name": "ARJN",
	}
	enrichRequestMetadataFromISRC(context.Background(), reqMap)
	if reqMap["cover_url"] != "https://cdn.example/kalyani.jpg" {
		t.Fatalf("expected cover_url from ISRC lookup, got %v", reqMap["cover_url"])
	}

	// 2. When ISRC fails, falls back cleanly to search provider matching track & artist.
	customSearchExtension = func(_ context.Context, providerID, _, _ string) (string, error) {
		if providerID == "deezer" {
			return `[{"name":"","artists":"","cover_url":"https://bad.example/empty.jpg"},{"name":"KALYANI","artists":"ARJN, KDS","cover_url":"https://cdn.example/search.jpg"}]`, nil
		}
		return "[]", nil
	}
	reqNoISRC := map[string]interface{}{
		"track_name":  "KALYANI",
		"artist_name": "ARJN",
	}
	enrichRequestMetadataFromISRC(context.Background(), reqNoISRC)
	if reqNoISRC["cover_url"] != "https://cdn.example/search.jpg" {
		t.Fatalf("expected cover_url from search fallback, got %v", reqNoISRC["cover_url"])
	}
}

func TestDownloadCoverTempFileDetection(t *testing.T) {
	pngHeader := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 1}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngHeader)
	}))
	defer srv.Close()

	basePath := filepath.Join(t.TempDir(), "track.flac")
	coverPath := downloadCoverTempFile(basePath, srv.URL)
	if coverPath == "" {
		t.Fatal("expected downloaded temp cover path")
	}
	defer os.Remove(coverPath)

	if filepath.Ext(coverPath) != ".png" {
		t.Fatalf("expected .png extension from content sniffing, got %s", coverPath)
	}

	// Non-image HTML response should be rejected instead of passed to ffmpeg.
	htmlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<html><body>blocked</body></html>"))
	}))
	defer htmlSrv.Close()
	if bad := downloadCoverTempFile(basePath, htmlSrv.URL); bad != "" {
		_ = os.Remove(bad)
		t.Fatalf("expected non-image cover response to be rejected, got %s", bad)
	}
}
