$ErrorActionPreference = "Stop"

Write-Host "Syncing rust_backend from upstream..." -ForegroundColor Cyan

# Path to the vendored rust_backend inside the repo
$ScriptDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$RepoRoot = Resolve-Path "$ScriptDir\.."
$VENDORED_DIR = Join-Path $RepoRoot "internal\rust_backend"

# Temporary directory for cloning upstream
$Guid = [Guid]::NewGuid().Guid
$TMP_DIR = Join-Path $env:TEMP "flacapi-sync-$Guid"

# Upstream repository (Mornye)
$UPSTREAM_REPO = "https://github.com/mornyeapp/Mornye.git"

# Clone upstream (depth 1 for speed)
git clone --depth 1 $UPSTREAM_REPO $TMP_DIR

# Ensure vendored directory exists and is clean
if (Test-Path $VENDORED_DIR) {
    Remove-Item -Recurse -Force "$VENDORED_DIR\*"
} else {
    New-Item -ItemType Directory -Path $VENDORED_DIR -Force | Out-Null
}

# Copy the rust_backend directory from the clone to our vendored location
Copy-Item -Path "$TMP_DIR\rust_backend\*" -Destination $VENDORED_DIR -Recurse -Force

# Clean up the temporary folder
Remove-Item -Recurse -Force $TMP_DIR

Write-Host "rust_backend sync completed." -ForegroundColor Green
