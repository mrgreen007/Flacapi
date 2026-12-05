package backend

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
)

var reqCounter atomic.Uint64

func nextRequestID(prefix string) string {
	return fmt.Sprintf("%s-%d", prefix, reqCounter.Add(1))
}

// InstalledExtension describes an extension loaded by mornye-desktop.
type InstalledExtension struct {
	ID                    string         `json:"id"`
	Name                  string         `json:"name"`
	DisplayName           string         `json:"display_name"`
	Version               string         `json:"version"`
	Types                 []string       `json:"types"`
	Enabled               bool           `json:"enabled"`
	Status                string         `json:"status"`
	ErrorMessage          string         `json:"error_message,omitempty"`
	HasMetadataProvider   bool           `json:"has_metadata_provider"`
	HasDownloadProvider   bool           `json:"has_download_provider"`
	HasLyricsProvider     bool           `json:"has_lyrics_provider"`
	SkipMetadataEnrich    bool           `json:"skip_metadata_enrichment"`
	SkipLyrics            bool           `json:"skip_lyrics"`
	StopProviderFallback  bool           `json:"stop_provider_fallback"`
	Capabilities          map[string]any `json:"capabilities,omitempty"`
}

// RepoExtension describes an extension entry returned by getRepoCatalog.
type RepoExtension struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	DisplayName      string `json:"display_name"`
	Version          string `json:"version"`
	IsInstalled      bool   `json:"is_installed"`
	HasUpdate        bool   `json:"has_update"`
	InstalledVersion string `json:"installed_version"`
	RegistryURL      string `json:"registry_url"`
	RegistryName     string `json:"registry_name"`
}

// RepoCatalog describes the full response of getRepoCatalog.
type RepoCatalog struct {
	Sources    []json.RawMessage `json:"sources"`
	Extensions []RepoExtension   `json:"extensions"`
}

// PendingAuthRequest represents a verification challenge waiting on user action.
type PendingAuthRequest struct {
	ExtensionID   string `json:"extension_id"`
	AuthURL       string `json:"auth_url"`
	CallbackURL   string `json:"callback_url,omitempty"`
	ExtensionName string `json:"extension_name,omitempty"`
}

// InitExtensionSystem initializes the Rust extension manager and environment.
func InitExtensionSystem(extensionsDir, dataDir, masterKey string, allowedDirs []string) error {
	return CallVoid(context.Background(), "initExtensionSystem", map[string]any{
		"extensions_dir":      extensionsDir,
		"data_dir":            dataDir,
		"master_key":          masterKey,
		"allowed_directories": allowedDirs,
	})
}

// LoadExtensionsFromDir loads all extensions from the initialized source directory.
func LoadExtensionsFromDir(dirPath string) (string, error) {
	return CallString(context.Background(), "loadExtensionsFromDir", map[string]any{
		"dir_path": dirPath,
	})
}

// SetExtensionEnabled enables or disables an installed extension.
func SetExtensionEnabled(extensionID string, enabled bool) error {
	return CallVoid(context.Background(), "setExtensionEnabled", map[string]any{
		"extension_id": extensionID,
		"enabled":      enabled,
	})
}

// GetInstalledExtensions returns all loaded extension summaries.
func GetInstalledExtensions() ([]InstalledExtension, error) {
	raw, err := CallString(context.Background(), "getInstalledExtensions", nil)
	if err != nil {
		return nil, err
	}
	if raw == "" {
		return nil, nil
	}
	var list []InstalledExtension
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil, fmt.Errorf("parse installed extensions: %w", err)
	}
	return list, nil
}

// GetExtensionSettings reads the persisted settings map for an extension.
func GetExtensionSettings(extensionID string) (map[string]any, error) {
	raw, err := CallString(context.Background(), "getExtensionSettings", map[string]any{
		"extension_id": extensionID,
	})
	if err != nil {
		return nil, err
	}
	out := make(map[string]any)
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			return nil, fmt.Errorf("parse extension settings: %w", err)
		}
	}
	return out, nil
}

// SetExtensionSettings replaces persisted settings for an extension.
func SetExtensionSettings(extensionID string, settings map[string]any) error {
	encoded, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	return CallVoid(context.Background(), "setExtensionSettings", map[string]any{
		"extension_id": extensionID,
		"settings":     string(encoded),
	})
}

// MergeExtensionSettings merges keys into an extension's existing persisted settings.
func MergeExtensionSettings(extensionID string, updates map[string]any) error {
	current, err := GetExtensionSettings(extensionID)
	if err != nil {
		current = make(map[string]any)
	}
	for k, v := range updates {
		current[k] = v
	}
	return SetExtensionSettings(extensionID, current)
}

// SetProviderPriority configures download provider fallback order.
func SetProviderPriority(ids []string) error {
	encoded, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	return CallVoid(context.Background(), "setProviderPriority", map[string]any{
		"priority": string(encoded),
	})
}

// SetMetadataProviderPriority configures metadata provider search order.
func SetMetadataProviderPriority(ids []string) error {
	encoded, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	return CallVoid(context.Background(), "setMetadataProviderPriority", map[string]any{
		"priority": string(encoded),
	})
}

// SetDownloadFallbackExtensionIDs restricts automatic download fallbacks to the given IDs.
func SetDownloadFallbackExtensionIDs(ids []string) error {
	encoded, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	return CallVoid(context.Background(), "setDownloadFallbackExtensionIds", map[string]any{
		"extension_ids": string(encoded),
	})
}

// SetAllowPrivateNetwork allows or denies requests to private/local network hosts.
func SetAllowPrivateNetwork(allowed bool) error {
	return CallVoid(context.Background(), "setAllowPrivateNetwork", map[string]any{
		"allowed": allowed,
	})
}

// SetNetworkCompatibilityOptions configures HTTP fallback and TLS verification options.
func SetNetworkCompatibilityOptions(allowHTTP, insecureTLS bool) error {
	return CallVoid(context.Background(), "setNetworkCompatibilityOptions", map[string]any{
		"allow_http":   allowHTTP,
		"insecure_tls": insecureTLS,
	})
}

// InitExtensionRepo initializes the remote extension repository client.
func InitExtensionRepo(cacheDir string) error {
	return CallVoid(context.Background(), "initExtensionRepo", map[string]any{
		"cache_dir": cacheDir,
	})
}

// ResolveRepoRegistryURL resolves a GitHub repository URL or direct registry URL to its registry JSON URL.
func ResolveRepoRegistryURL(registryURL string) (string, error) {
	return CallString(context.Background(), "resolveRepoRegistryUrl", map[string]any{
		"registry_url": registryURL,
	})
}

// SetRepoRegistryURLs sets the active registry URLs in the extension repository client.
func SetRepoRegistryURLs(urls []string) error {
	return CallVoid(context.Background(), "setRepoRegistryUrls", map[string]any{
		"registry_urls": urls,
	})
}

// GetRepoCatalog fetches the combined repository catalog.
func GetRepoCatalog(forceRefresh bool) (*RepoCatalog, error) {
	raw, err := CallString(context.Background(), "getRepoCatalog", map[string]any{
		"force_refresh": forceRefresh,
	})
	if err != nil {
		return nil, err
	}
	var catalog RepoCatalog
	if err := json.Unmarshal([]byte(raw), &catalog); err != nil {
		return nil, fmt.Errorf("parse repo catalog: %w", err)
	}
	return &catalog, nil
}

// DownloadRepoExtension downloads an extension package from the configured registry into destDir.
func DownloadRepoExtension(extensionID, destDir, registryURL string) (string, error) {
	return CallString(context.Background(), "downloadRepoExtension", map[string]any{
		"extension_id": extensionID,
		"dest_dir":     destDir,
		"registry_url": registryURL,
	})
}

// UpgradeExtension upgrades an installed extension from a local package path.
func UpgradeExtension(filePath string) (string, error) {
	return CallString(context.Background(), "upgradeExtension", map[string]any{
		"file_path": filePath,
	})
}

// AcquireDownloadDirectory grants temporary write access for a download staging directory.
func AcquireDownloadDirectory(dirPath string) (string, error) {
	return CallString(context.Background(), "acquireDownloadDirectory", map[string]any{
		"path": dirPath,
	})
}

// ReleaseDownloadDirectory revokes a temporary download directory grant.
func ReleaseDownloadDirectory(token string) error {
	if token == "" {
		return nil
	}
	return CallVoid(context.Background(), "releaseDownloadDirectory", map[string]any{
		"token": token,
	})
}

// SetDownloadDirectory sets the allowed output directory on the backend.
func SetDownloadDirectory(dirPath string) error {
	return CallVoid(context.Background(), "setDownloadDirectory", map[string]any{
		"path": dirPath,
	})
}

// DownloadByStrategy executes a download request through the Rust download planner.
func DownloadByStrategy(ctx context.Context, req map[string]any) (string, error) {
	raw, err := json.Marshal(req)
	if err != nil {
		return "", err
	}
	return CallString(ctx, "downloadByStrategy", string(raw))
}

// GetAllDownloadProgress returns the current download progress snapshot.
func GetAllDownloadProgress() (*MultiProgress, error) {
	raw, err := CallString(context.Background(), "getAllDownloadProgress", nil)
	if err != nil {
		return nil, err
	}
	var out MultiProgress
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			return nil, fmt.Errorf("parse download progress: %w", err)
		}
	}
	if out.Items == nil {
		out.Items = make(map[string]ProgressItem)
	}
	return &out, nil
}

// ClearItemProgress clears tracking state for an item ID in Rust.
func ClearItemProgress(itemID string) error {
	return CallVoid(context.Background(), "clearItemProgress", map[string]any{
		"item_id": itemID,
	})
}

// CancelDownload cancels an active download task in Rust.
func CancelDownload(itemID string) error {
	return CallVoid(context.Background(), "cancelDownload", map[string]any{
		"item_id": itemID,
	})
}

// CustomSearchWithExtension runs customSearch on an extension provider.
func CustomSearchWithExtension(ctx context.Context, extensionID, query, optionsJSON string) (string, error) {
	if optionsJSON == "" {
		optionsJSON = "{}"
	}
	return CallString(ctx, "customSearchWithExtension", map[string]any{
		"request_id":   nextRequestID("search"),
		"extension_id": extensionID,
		"query":        query,
		"options":      optionsJSON,
	})
}

// GetProviderMetadata fetches metadata from a provider by resource type and ID.
func GetProviderMetadata(ctx context.Context, providerID, resourceType, resourceID string) (string, error) {
	return CallString(ctx, "getProviderMetadata", map[string]any{
		"provider_id":   providerID,
		"resource_type": resourceType,
		"resource_id":   resourceID,
	})
}

// SearchDeezerByISRC resolves track metadata from Deezer using an ISRC.
func SearchDeezerByISRC(ctx context.Context, isrc, itemID string) (string, error) {
	return CallString(ctx, "searchDeezerByISRC", map[string]any{
		"isrc":    isrc,
		"item_id": itemID,
	})
}

// ConvertSpotifyToDeezer resolves a Spotify track or album ID to Deezer metadata.
func ConvertSpotifyToDeezer(ctx context.Context, resourceType, spotifyID string) (string, error) {
	return CallString(ctx, "convertSpotifyToDeezer", map[string]any{
		"resource_type": resourceType,
		"spotify_id":    spotifyID,
	})
}

// GetTrackPlatformLinks resolves cross-platform links for a Spotify track ID or ISRC.
func GetTrackPlatformLinks(ctx context.Context, spotifyID, isrc string) (string, error) {
	return CallString(ctx, "getTrackPlatformLinks", map[string]any{
		"spotify_id": spotifyID,
		"isrc":       isrc,
	})
}

// HandleURLWithExtension resolves a music service URL using the matching extension handler.
func HandleURLWithExtension(ctx context.Context, rawURL string) (string, error) {
	return CallString(ctx, "handleURLWithExtension", map[string]any{
		"url": rawURL,
	})
}

// GetLyricsLRCWithSource fetches LRC lyrics and source metadata for a track.
func GetLyricsLRCWithSource(ctx context.Context, spotifyID, trackName, artistName string, durationMs int64) (string, error) {
	return CallString(ctx, "getLyricsLRCWithSource", map[string]any{
		"spotify_id":  spotifyID,
		"track_name":  trackName,
		"artist_name": artistName,
		"duration_ms": durationMs,
	})
}

// GetExtensionPendingAuth returns any pending verification challenge for an extension.
func GetExtensionPendingAuth(extensionID string) (*PendingAuthRequest, error) {
	raw, err := CallString(context.Background(), "getExtensionPendingAuth", map[string]any{
		"extension_id": extensionID,
	})
	if err != nil {
		return nil, err
	}
	if raw == "" || raw == "null" {
		return nil, nil
	}
	var req PendingAuthRequest
	if err := json.Unmarshal([]byte(raw), &req); err != nil {
		return nil, fmt.Errorf("parse pending auth: %w", err)
	}
	if req.AuthURL == "" {
		return nil, nil
	}
	return &req, nil
}

// CompleteExtensionSessionGrant completes a signed-session verification challenge.
func CompleteExtensionSessionGrant(extensionID, grant string) error {
	_, err := CallBool(context.Background(), "completeExtensionSessionGrant", map[string]any{
		"extension_id": extensionID,
		"grant":        grant,
	})
	return err
}

// QueueExtensionCallbackURL queues a mornye:// callback URL and processes it if accepted.
func QueueExtensionCallbackURL(callbackURL string) (bool, error) {
	return CallBool(context.Background(), "queueExtensionCallbackUrl", map[string]any{
		"url": callbackURL,
	})
}

// ProcessPendingExtensionCallbacks processes queued extension auth callbacks.
func ProcessPendingExtensionCallbacks() error {
	return CallVoid(context.Background(), "processPendingExtensionCallbacks", nil)
}

// InvokeExtensionAction invokes a named action on an extension.
func InvokeExtensionAction(extensionID, action string) (string, error) {
	return CallString(context.Background(), "invokeExtensionAction", map[string]any{
		"extension_id": extensionID,
		"action":       action,
	})
}

// CheckHiResAuthenticity runs Rust's FLAC Hi-Res authenticity inspection on a file.
func CheckHiResAuthenticity(ctx context.Context, filePath string) (string, error) {
	return CallString(ctx, "checkHiResAuthenticity", map[string]any{
		"file_path":    filePath,
		"options_json": "",
	})
}

// CleanupExtensions shuts down the Rust extension manager cleanly.
func CleanupExtensions() error {
	_ = nativeUnsubscribe(kindDownloadProgress)
	return CallVoid(context.Background(), "cleanupExtensions", nil)
}
