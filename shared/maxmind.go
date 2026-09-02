package shared

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"main/logger"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/viper"
	"go.uber.org/zap"
)

const maxFileSize = 100 << 20 // 100 MB

// MaxMind publishes new GeoLite2 builds roughly twice a week, so this keeps
// data at most a few days stale by default.
const defaultGeoIPRefreshInterval = 72 * time.Hour

func DownloadGeoLiteDB() (string, error) {
	return ensureGeoLiteEdition("GeoLite2-City")
}

func DownloadGeoLiteASNDB() (string, error) {
	return ensureGeoLiteEdition("GeoLite2-ASN")
}

// GetGeoIPRefreshInterval returns how often the background refresher should
// re-download the GeoLite2 databases, configurable via
// GEOIP_REFRESH_INTERVAL_HOURS.
func GetGeoIPRefreshInterval() time.Duration {
	hours := viper.GetInt("GEOIP_REFRESH_INTERVAL_HOURS")
	if hours <= 0 {
		return defaultGeoIPRefreshInterval
	}
	return time.Duration(hours) * time.Hour
}

// StartGeoIPRefresher periodically re-downloads the GeoLite2-City and
// GeoLite2-ASN databases in the background. Lookups open the .mmdb file
// fresh on every request (see LookupIP/LookupASN), so atomically replacing
// the file here is enough for new data to take effect without restarting
// the process. A failed refresh is logged and leaves the previous file in
// place.
func StartGeoIPRefresher(interval time.Duration) {
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for range ticker.C {
			refreshEdition("GeoLite2-City")
			refreshEdition("GeoLite2-ASN")
		}
	}()
}

func refreshEdition(editionID string) {
	if _, err := downloadGeoLiteEdition(editionID); err != nil {
		logger.Error("Failed to refresh GeoLite2 database, keeping previous copy",
			zap.String("edition", editionID), zap.Error(err))
		return
	}
	logger.Info("Refreshed GeoLite2 database", zap.String("edition", editionID))
}

// ensureGeoLiteEdition downloads the given edition, falling back to an
// existing on-disk copy (e.g. persisted via a mounted volume across
// restarts) if the download fails, so a transient MaxMind outage doesn't
// take geolocation down entirely.
func ensureGeoLiteEdition(editionID string) (string, error) {
	path, err := downloadGeoLiteEdition(editionID)
	if err == nil {
		return path, nil
	}

	existing := geoLiteDBPath(editionID)
	if info, statErr := os.Stat(existing); statErr == nil && !info.IsDir() {
		logger.Warn("Using existing on-disk GeoLite2 database after download failure",
			zap.String("edition", editionID), zap.Error(err))
		return existing, nil
	}

	return "", err
}

func geoLiteDBPath(editionID string) string {
	return filepath.Join("geoip", editionID+".mmdb")
}

func downloadGeoLiteEdition(editionID string) (string, error) {
	licenseKey := viper.GetString("MAXMIND_LICENSE_ID")
	if licenseKey == "" {
		return "", fmt.Errorf("MAXMIND_LICENSE_ID environment variable is not set")
	}

	if err := os.MkdirAll("geoip", 0755); err != nil {
		return "", fmt.Errorf("failed to create geoip folder: %w", err)
	}

	url := fmt.Sprintf(
		"https://download.maxmind.com/app/geoip_download?edition_id=%s&license_key=%s&suffix=tar.gz",
		editionID, licenseKey,
	)

	resp, err := http.Get(url)
	if err != nil {
		return "", fmt.Errorf("failed to download %s: %w", editionID, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("unexpected status code: %d", resp.StatusCode)
	}

	gzReader, err := gzip.NewReader(resp.Body)
	if err != nil {
		return "", fmt.Errorf("failed to create gzip reader: %w", err)
	}
	defer gzReader.Close()

	tarReader := tar.NewReader(gzReader)

	var mmdbFilename string

	for {
		header, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", fmt.Errorf("failed to read tar entry: %w", err)
		}

		if header.Typeflag == tar.TypeDir {
			continue
		}

		if !strings.HasSuffix(header.Name, ".mmdb") {
			continue
		}

		if header.Size > maxFileSize {
			return "", fmt.Errorf("tar entry %s claims size %d which exceeds limit of %d bytes", header.Name, header.Size, maxFileSize)
		}

		baseName := filepath.Base(header.Name)
		destPath := filepath.Join("geoip", baseName)
		// Download to a temp file and rename into place so a lookup
		// racing with a refresh never sees a partially written file.
		tmpPath := destPath + ".tmp"

		outFile, err := os.Create(tmpPath)
		if err != nil {
			return "", fmt.Errorf("failed to create file %s: %w", tmpPath, err)
		}

		written, err := io.Copy(outFile, io.LimitReader(tarReader, maxFileSize))
		if err != nil {
			outFile.Close()
			os.Remove(tmpPath)
			return "", fmt.Errorf("failed to write file %s: %w", tmpPath, err)
		}
		if written >= maxFileSize {
			outFile.Close()
			os.Remove(tmpPath)
			return "", fmt.Errorf("file %s exceeds maximum allowed size of %d bytes, aborting", destPath, maxFileSize)
		}
		outFile.Close()

		if err := os.Rename(tmpPath, destPath); err != nil {
			os.Remove(tmpPath)
			return "", fmt.Errorf("failed to move %s into place: %w", destPath, err)
		}

		mmdbFilename = baseName
	}

	if mmdbFilename == "" {
		return "", fmt.Errorf("no .mmdb file found in the downloaded archive")
	}

	return filepath.Join("geoip", mmdbFilename), nil
}
