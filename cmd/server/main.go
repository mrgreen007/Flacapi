package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/gorilla/handlers"

	"sabuj.in/flacapi/internal/api"
	"sabuj.in/flacapi/internal/backend"
)

func loadDotEnv() {
	content, err := os.ReadFile(".env")
	if err != nil {
		return // Quiet if not found
	}
	lines := strings.Split(string(content), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) == 2 {
			key := strings.TrimSpace(parts[0])
			val := strings.TrimSpace(parts[1])
			// Handle inline comments and quotes properly
			if strings.HasPrefix(val, `"`) {
				endIdx := strings.Index(val[1:], `"`)
				if endIdx != -1 {
					val = val[1 : 1+endIdx]
				} else {
					val = strings.Trim(val, `"'`)
				}
			} else if strings.HasPrefix(val, `'`) {
				endIdx := strings.Index(val[1:], `'`)
				if endIdx != -1 {
					val = val[1 : 1+endIdx]
				} else {
					val = strings.Trim(val, `"'`)
				}
			} else {
				// Strip trailing comments starting with #
				if hashIdx := strings.Index(val, "#"); hashIdx != -1 {
					val = strings.TrimSpace(val[:hashIdx])
				}
				val = strings.Trim(val, `"'`)
			}
			if os.Getenv(key) == "" { // Don't override already set shell vars
				_ = os.Setenv(key, val)
			}
		}
	}
}

func main() {
	// First load local definitions from file if running outside runtime containers
	loadDotEnv()

	// Default directory paths
	dataDir := "./data"
	extensionsDir := "./extensions"
	downloadsDir := "./downloads"

	absDataDir, err := filepath.Abs(dataDir)
	if err != nil {
		log.Fatalf("Invalid data directory path %s: %v", dataDir, err)
	}
	absExtDir, err := filepath.Abs(extensionsDir)
	if err != nil {
		log.Fatalf("Invalid extensions directory path %s: %v", extensionsDir, err)
	}
	absDownloadsDir, err := filepath.Abs(downloadsDir)
	if err != nil {
		log.Fatalf("Invalid downloads directory path %s: %v", downloadsDir, err)
	}

	// Ensure directories exist
	if mkErr := os.MkdirAll(absDataDir, 0755); mkErr != nil {
		log.Fatalf("Failed to create data directory %s: %v", absDataDir, mkErr)
	}
	if mkErr := os.MkdirAll(absExtDir, 0755); mkErr != nil {
		log.Fatalf("Failed to create extensions directory %s: %v", absExtDir, mkErr)
	}
	if mkErr := os.MkdirAll(absDownloadsDir, 0755); mkErr != nil {
		log.Fatalf("Failed to create downloads directory %s: %v", absDownloadsDir, mkErr)
	}

	// Determine active source extensions directory
	srcExtDir := absExtDir
	if _, statErr := os.Stat(filepath.Join(absExtDir, "extensions")); statErr == nil {
		srcExtDir = filepath.Join(absExtDir, "extensions")
	}

	// Point run-time extensions to the system temporary pool to prevent volume mount permission issues in containers
	runExtDir := filepath.Join(os.TempDir(), "mornye_extensions_run")
	_ = os.RemoveAll(runExtDir)
	if mkErr := os.MkdirAll(runExtDir, 0755); mkErr != nil {
		log.Fatalf("Failed to create run-time extensions directory %s: %v", runExtDir, mkErr)
	}

	// Flush any residual garbage accumulated from abrupt crashes in transaction staging pools
	_ = os.RemoveAll(filepath.Join(os.TempDir(), "mornye_staging"))

	// Copy JavaScript extension packages to the run-time directory
	if copyErr := copyExtensions(srcExtDir, runExtDir); copyErr != nil {
		log.Printf("Warning: Failed to copy extension packages from %s to %s: %v", srcExtDir, runExtDir, copyErr)
	}

	// Configure handler base directory & state
	api.DataDir = absDataDir
	api.DefaultDownloadDir = absDownloadsDir
	api.AdditionalAllowedDirs = append(api.AdditionalAllowedDirs, absDownloadsDir)
	api.LoadDownloadStates()

	if convStrat := os.Getenv("FLACAPI_CONVERSION_STRATEGY"); convStrat != "" {
		api.ConversionStrategy = strings.TrimSpace(convStrat)
	}

	// Initialize mornye-desktop Rust backend
	if initErr := backend.Init(backend.Config{
		AppSupportDir: absDataDir,
		DocumentsDir:  absDownloadsDir,
		TempDir:       os.TempDir(),
		AppVersion:    "5.5.0",
	}); initErr != nil {
		log.Fatalf("Failed to initialize mornye-desktop backend: %v", initErr)
	}

	masterKey, err := backend.EnsureMasterKey(absDataDir)
	if err != nil {
		log.Fatalf("Failed to prepare extension storage master key: %v", err)
	}

	// Bootstrap extension system using the clean run-time directory
	if sysErr := backend.InitExtensionSystem(runExtDir, absDataDir, masterKey, []string{absDownloadsDir}); sysErr != nil {
		log.Printf("Warning: Failed to initialize extension system: %v", sysErr)
	} else {
		log.Println("Extension system initialized successfully")
		loaded, loadErr := backend.LoadExtensionsFromDir(runExtDir)
		if loadErr != nil {
			log.Printf("Warning: Failed to load extensions from %s: %v", runExtDir, loadErr)
		} else {
			log.Printf("Loaded extensions: %s", loaded)
			startupExtIDs := []string{
				"amazon",
				"apple-music",
				"beatport",
				"bugs-music",
				"deezer",
				"genie-music",
				"jellyfin",
				"jiosaavn",
				"melon-music",
				"qobuz-web",
				"soundcloud",
				"spotify-web",
				"tidal-web",
				"ytmusic-spotiflac",
			}
			if installed, instErr := backend.GetInstalledExtensions(); instErr == nil && len(installed) > 0 {
				startupExtIDs = startupExtIDs[:0]
				for _, ext := range installed {
					if ext.ID != "" {
						startupExtIDs = append(startupExtIDs, ext.ID)
					}
				}
			}
			for _, extID := range startupExtIDs {
				if enErr := backend.SetExtensionEnabled(extID, true); enErr != nil {
					log.Printf("Warning: Failed to enable extension %s: %v", extID, enErr)
				} else {
					log.Printf("Successfully enabled extension at startup: %s", extID)
				}
			}

			// Apply dynamic runtime configurations from environment variables via encrypted extension settings
			bootstrapExtensionConfigs()

			// Configure default fallback priorities for multi-provider lossless downloads
			defaultPriority := []string{
				"tidal-web",
				"qobuz-web",
				"deezer",
				"amazon",
				"beatport",
				"ytmusic-spotiflac",
				"soundcloud",
				"jiosaavn",
			}
			finalPriority := defaultPriority

			if customPriorityStr := os.Getenv("FLACAPI_PROVIDER_PRIORITY"); customPriorityStr != "" {
				var customParts []string
				for _, p := range strings.Split(customPriorityStr, ",") {
					if p = strings.TrimSpace(p); p != "" {
						customParts = append(customParts, p)
					}
				}
				if len(customParts) > 0 {
					finalPriority = customParts
					log.Printf("Custom provider priority applied from environment: %v", finalPriority)
				}
			}

			if prioErr := backend.SetProviderPriority(finalPriority); prioErr != nil {
				log.Printf("Warning: Failed to set provider priority: %v", prioErr)
			}
			if fbErr := backend.SetDownloadFallbackExtensionIDs(finalPriority); fbErr != nil {
				log.Printf("Warning: Failed to set download fallback IDs: %v", fbErr)
			}
			if metaPrioErr := backend.SetMetadataProviderPriority([]string{
				"apple-music",
				"spotify-web",
				"deezer",
				"tidal-web",
				"qobuz-web",
				"amazon",
				"beatport",
				"ytmusic-spotiflac",
				"soundcloud",
				"jiosaavn",
				"bugs-music",
				"melon-music",
				"genie-music",
			}); metaPrioErr != nil {
				log.Printf("Warning: Failed to set metadata provider priority: %v", metaPrioErr)
			}

			// Synchronize extensions with the latest available Mornye-Extension catalog on startup
			if os.Getenv("FLACAPI_AUTO_UPDATE_EXTENSIONS") != "false" {
				log.Println("Checking for updated extension payloads and refreshed mirror bundles from GitHub marketplace...")
				autoUpdateExtensions(absDataDir)
			}

			// Background worker to monitor and output pending extension verification/CAPTCHA URLs to the terminal console
			go pollPendingAuthRequests()
		}
	}

	r := chi.NewRouter()

	// Basic middleware
	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)

	// CORS
	corsHandler := handlers.CORS(
		handlers.AllowedOrigins([]string{"*"}),
		handlers.AllowedMethods([]string{"GET", "POST", "PUT", "DELETE", "OPTIONS"}),
		handlers.AllowedHeaders([]string{"Accept", "Content-Type", "Authorization", "X-Requested-With"}),
		handlers.AllowCredentials(),
	)

	// Health check endpoint
	r.Get("/health", handleHealth)

	// API Routing (v2)
	r.Route("/api/v1", func(r chi.Router) {
		// Custom Extension Search
		r.Post("/search", api.HandleCustomSearch)

		// Downloads & Progress
		r.Post("/download/strategy", api.HandleDownloadByStrategy)
		r.Get("/download/progress", api.HandleGetDownloadProgress)
		r.Get("/download/progress/delta", api.HandleGetAllDownloadProgressDelta)
		r.Get("/download/file", api.HandleDownloadFile)

		// Item Progress Lifecycle
		r.Post("/download/item/clear", api.HandleClearItemProgress)
		r.Post("/download/item/cancel", api.HandleCancelDownload)

		// Catalog & Resolution
		r.Post("/catalog/availability", api.HandleCheckAvailability)
		r.Post("/catalog/resolve-id", api.HandleResolveID)
		r.Post("/catalog/metadata", api.HandleGetProviderMetadata)
		r.Post("/catalog/resolve-url", api.HandleResolveURL)

		// Lyrics
		r.Post("/lyrics/get", api.HandleGetLyrics)

		// Authentication Redirect Callback
		r.HandleFunc("/auth/callback", api.HandleAuthCallback)
	})

	// Wrap router with CORS
	handler := corsHandler(r)

	srv := &http.Server{
		Addr:         ":8080",
		Handler:      handler,
		ReadTimeout:  15 * time.Minute,
		WriteTimeout: 15 * time.Minute,
		IdleTimeout:  60 * time.Second,
	}

	// Background cleanup worker for abandoned files
	retentionHours := 2
	if hoursStr := os.Getenv("FLACAPI_RETENTION_HOURS"); hoursStr != "" {
		var parseVal int
		if _, parseErr := fmt.Sscanf(hoursStr, "%d", &parseVal); parseErr == nil && parseVal > 0 {
			retentionHours = parseVal
		}
	}
	log.Printf("Starting background cleanup worker (retention window: %d hours)", retentionHours)

	cleanupTicker := time.NewTicker(10 * time.Minute)
	go func() {
		for range cleanupTicker.C {
			now := time.Now()
			api.DownloadStates.Range(func(key, value interface{}) bool {
				state := value.(*api.DownloadState)
				_, _, filePath, stagingDir, createdAt := state.Snapshot()
				if now.Sub(createdAt) > time.Duration(retentionHours)*time.Hour {
					log.Printf("[CleanupWorker] Purging expired download task %s", state.ItemID)
					if filePath != "" {
						if _, statErr := os.Stat(filePath); statErr == nil {
							_ = os.Remove(filePath)
						}
						if parentDir := filepath.Dir(filePath); parentDir != absDownloadsDir {
							_ = os.Remove(parentDir)
						}
					}
					if stagingDir != "" {
						_ = os.RemoveAll(stagingDir)
					}
					_ = backend.ClearItemProgress(state.ItemID)

					api.DownloadStates.Delete(key)
				}
				return true
			})
		}
	}()

	// Start server in a goroutine
	go func() {
		log.Println("Starting FLAC API server on :8080")
		if serveErr := srv.ListenAndServe(); serveErr != nil && serveErr != http.ErrServerClosed {
			log.Fatalf("ListenAndServe(): %v", serveErr)
		}
	}()

	// Wait for interrupt/SIGTERM signal to gracefully shutdown
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, os.Interrupt, syscall.SIGTERM)
	<-quit
	log.Println("Shutting down server...")

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if shutErr := srv.Shutdown(ctx); shutErr != nil {
		log.Fatalf("Server Shutdown: %v", shutErr)
	}
	_ = backend.CleanupExtensions()

	log.Println("Server stopped")
}

func handleHealth(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	type HealthResponse struct {
		Status   string      `json:"status"`
		Upstream interface{} `json:"upstream"`
	}

	res := HealthResponse{
		Status: "ok",
	}

	client := http.Client{
		Timeout: 3 * time.Second,
	}
	resp, err := client.Get("https://api.zarz.moe/v1/health")
	if err != nil {
		res.Upstream = map[string]interface{}{
			"status": "offline",
			"error":  err.Error(),
		}
	} else {
		defer resp.Body.Close()
		bodyBytes, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			res.Upstream = map[string]interface{}{
				"status": "unhealthy",
				"error":  fmt.Sprintf("failed to read response: %v", readErr),
			}
		} else {
			var uMap map[string]interface{}
			if unmarshalErr := json.Unmarshal(bodyBytes, &uMap); unmarshalErr == nil {
				if _, hasStatus := uMap["status"]; !hasStatus {
					if resp.StatusCode == http.StatusServiceUnavailable {
						uMap["status"] = "maintenance"
					} else if resp.StatusCode != http.StatusOK {
						uMap["status"] = "unhealthy"
					} else {
						uMap["status"] = "ok"
					}
				}
				res.Upstream = uMap
			} else {
				statusStr := "unhealthy"
				if resp.StatusCode == http.StatusServiceUnavailable {
					statusStr = "maintenance"
				}
				res.Upstream = map[string]interface{}{
					"status": statusStr,
					"error":  fmt.Sprintf("HTTP status %d: %s", resp.StatusCode, string(bodyBytes)),
				}
			}
		}
	}

	respBytes, marshalErr := json.Marshal(res)
	if marshalErr != nil {
		_, _ = w.Write([]byte(`{"status":"ok","upstream":{"status":"unknown","error":"failed to marshal health response"}}`))
		return
	}
	_, _ = w.Write(respBytes)
}

func pollPendingAuthRequests() {
	printed := make(map[string]string)
	ticker := time.NewTicker(2 * time.Second)
	for range ticker.C {
		for _, extID := range api.SignedSessionExtensions {
			req, err := backend.GetExtensionPendingAuth(extID)
			if err != nil || req == nil {
				delete(printed, extID)
				continue
			}
			if printed[extID] != req.AuthURL {
				log.Printf("\n[AUTHENTICATION REQUIRED] Extension '%s' requires verification.\nTo authenticate, please open this URL in your browser and complete the challenge:\n--> %s\n", req.ExtensionID, req.AuthURL)
				printed[extID] = req.AuthURL
			}
		}
	}
}

func copyExtensions(srcDir, destDir string) error {
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return err
	}
	preferred := make(map[string]bool)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		lower := strings.ToLower(entry.Name())
		if strings.HasSuffix(lower, ".sflx") {
			preferred[strings.TrimSuffix(lower, ".sflx")] = true
		} else if strings.HasSuffix(lower, ".mornye-ext") {
			preferred[strings.TrimSuffix(lower, ".mornye-ext")] = true
		}
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		lower := strings.ToLower(entry.Name())
		// Skip Python-only utilities bundle; Mornye's Rust runtime loads JS extensions only.
		if lower == "utilities.sflx" {
			continue
		}
		// Skip legacy .spotiflac-ext packages when a native .sflx or .mornye-ext bundle exists.
		if strings.HasSuffix(lower, ".spotiflac-ext") && preferred[strings.TrimSuffix(lower, ".spotiflac-ext")] {
			continue
		}
		if strings.HasSuffix(lower, ".sflx") || strings.HasSuffix(lower, ".mornye-ext") || strings.HasSuffix(lower, ".spotiflac-ext") {
			srcFile := filepath.Join(srcDir, entry.Name())
			destFile := filepath.Join(destDir, entry.Name())
			if err := copyFile(srcFile, destFile); err != nil {
				return err
			}
		}
	}
	return nil
}

func autoUpdateExtensions(absDataDir string) {
	if err := backend.InitExtensionRepo(absDataDir); err != nil {
		log.Printf("[ExtensionSync] Failed to initialize repository client: %v", err)
		return
	}

	defaultRepo := "https://github.com/mornyeapp/Mornye-Extension"
	if customRepo := strings.TrimSpace(os.Getenv("FLACAPI_EXTENSION_STORE_URL")); customRepo != "" {
		defaultRepo = customRepo
	}

	resolvedURL, err := backend.ResolveRepoRegistryURL(defaultRepo)
	if err != nil {
		log.Printf("[ExtensionSync] Failed to resolve store registry URL %s: %v", defaultRepo, err)
		return
	}
	if setErr := backend.SetRepoRegistryURLs([]string{resolvedURL}); setErr != nil {
		log.Printf("[ExtensionSync] Failed to configure store registry URL: %v", setErr)
		return
	}

	catalog, err := backend.GetRepoCatalog(true)
	if err != nil {
		log.Printf("[ExtensionSync] Network synchronization failed, deferring to cached packages: %v", err)
		return
	}

	tempDir := filepath.Join(os.TempDir(), "mornye_extension_sync_tmp")
	_ = os.RemoveAll(tempDir)
	if err := os.MkdirAll(tempDir, 0755); err != nil {
		log.Printf("[ExtensionSync] Local staging access denied: %v", err)
		return
	}
	defer os.RemoveAll(tempDir)

	var upgradesPerformed int
	for _, ext := range catalog.Extensions {
		if ext.IsInstalled && ext.HasUpdate {
			log.Printf("[ExtensionSync] Identified active patch for %s: [v%s -> v%s]", ext.DisplayName, ext.InstalledVersion, ext.Version)

			filePath, err := backend.DownloadRepoExtension(ext.ID, tempDir, ext.RegistryURL)
			if err != nil {
				log.Printf("[ExtensionSync] Transfer aborted for %s: %v", ext.DisplayName, err)
				continue
			}

			if _, err := backend.UpgradeExtension(filePath); err != nil {
				log.Printf("[ExtensionSync] Environment commit failed for %s: %v", ext.DisplayName, err)
				continue
			}

			upgradesPerformed++
			log.Printf("[ExtensionSync] Hotfix successfully propagated for %s", ext.DisplayName)
		}
	}

	if upgradesPerformed > 0 {
		log.Printf("[ExtensionSync] Re-integrated system configuration with %d hotfixes injected successfully", upgradesPerformed)
	} else {
		log.Println("[ExtensionSync] Infrastructure baseline validated; all modules report absolute parity with master.")
	}
}

func copyFile(src, dest string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

func bootstrapExtensionConfigs() {
	if strings.EqualFold(strings.TrimSpace(os.Getenv("FLACAPI_ALLOW_PRIVATE_NETWORK")), "true") {
		if err := backend.SetAllowPrivateNetwork(true); err != nil {
			log.Printf("Warning: Failed to enable private network access: %v", err)
		}
		_ = backend.SetNetworkCompatibilityOptions(true, false)
	}

	tidalUpdates := make(map[string]any)
	if tidalMirror := strings.TrimSpace(os.Getenv("FLACAPI_TIDAL_MIRROR_URL")); tidalMirror != "" {
		tidalUpdates["downloadApiUrl"] = tidalMirror
	}
	if tidalToken := strings.TrimSpace(os.Getenv("FLACAPI_TIDAL_TOKEN")); tidalToken != "" {
		tidalUpdates["publicToken"] = tidalToken
	}
	if tidalCustom := strings.TrimSpace(os.Getenv("FLACAPI_TIDAL_CUSTOM_ENDPOINT")); tidalCustom != "" {
		tidalUpdates["customEndpoint"] = tidalCustom
	}
	if len(tidalUpdates) > 0 {
		applyExtensionSettingMap("tidal-web", tidalUpdates)
	}

	qobuzUpdates := make(map[string]any)
	if qobuzCustom := strings.TrimSpace(os.Getenv("FLACAPI_QOBUZ_CUSTOM_ENDPOINT")); qobuzCustom != "" {
		qobuzUpdates["customEndpoint"] = qobuzCustom
	}
	if qobuzKey := strings.TrimSpace(os.Getenv("FLACAPI_QOBUZ_CUSTOM_API_KEY")); qobuzKey != "" {
		qobuzUpdates["customEndpointApiKey"] = qobuzKey
	}
	if len(qobuzUpdates) > 0 {
		applyExtensionSettingMap("qobuz-web", qobuzUpdates)
	}

	amazonUpdates := make(map[string]any)
	if amazonCustom := strings.TrimSpace(os.Getenv("FLACAPI_AMAZON_CUSTOM_ENDPOINT")); amazonCustom != "" {
		amazonUpdates["customEndpoint"] = amazonCustom
	}
	if amazonToken := strings.TrimSpace(os.Getenv("FLACAPI_AMAZON_CUSTOM_TOKEN")); amazonToken != "" {
		amazonUpdates["customEndpointApiKey"] = amazonToken
	}
	if len(amazonUpdates) > 0 {
		applyExtensionSettingMap("amazon", amazonUpdates)
	}
}

func applyExtensionSettingMap(extID string, updates map[string]any) {
	if err := backend.MergeExtensionSettings(extID, updates); err != nil {
		log.Printf("Warning: Failed to apply dynamic settings to '%s': %v", extID, err)
		return
	}
	for k := range updates {
		log.Printf("Bootstrapped dynamic setting [%s] into encrypted config for '%s'.", k, extID)
	}
}
