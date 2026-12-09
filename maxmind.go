package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// maxFileSize is the largest database that is accepted
const maxFileSize = 200 << 20 // 200 MB

// downloadClient has a time limit, so a stuck download can't hang forever
var downloadClient = &http.Client{Timeout: 10 * time.Minute}

// maxmindCreds are the account details for downloading GeoLite2
type maxmindCreds struct {
	accountID  string
	licenseKey string
}

// maxmindCredentials reads MAXMIND_ACCOUNT_ID and MAXMIND_LICENSE_KEY. The
// older MAXMIND_LICENSE_ID still works, with the old download address.
func maxmindCredentials() (maxmindCreds, error) {
	creds := maxmindCreds{
		accountID:  strings.TrimSpace(getEnv("MAXMIND_ACCOUNT_ID", "")),
		licenseKey: strings.TrimSpace(getEnv("MAXMIND_LICENSE_KEY", "")),
	}
	if creds.licenseKey == "" {
		if old := strings.TrimSpace(getEnv("MAXMIND_LICENSE_ID", "")); old != "" {
			slog.Warn("MAXMIND_LICENSE_ID is deprecated, set MAXMIND_ACCOUNT_ID and MAXMIND_LICENSE_KEY instead")
			creds.licenseKey = old
		}
	}
	if creds.licenseKey == "" {
		return creds, errors.New("set MAXMIND_ACCOUNT_ID and MAXMIND_LICENSE_KEY")
	}
	return creds, nil
}

// newRequest builds the download request. With an account ID it uses the
// current address with basic auth, so the key never ends up in a URL.
func (m maxmindCreds) newRequest(ctx context.Context, edition string) (*http.Request, error) {
	if m.accountID != "" {
		u := "https://download.maxmind.com/geoip/databases/" + url.PathEscape(edition) + "/download?suffix=tar.gz"
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		req.SetBasicAuth(m.accountID, m.licenseKey)
		return req, nil
	}
	q := url.Values{"edition_id": {edition}, "license_key": {m.licenseKey}, "suffix": {"tar.gz"}}
	return http.NewRequestWithContext(ctx, http.MethodGet, "https://download.maxmind.com/app/geoip_download?"+q.Encode(), nil)
}

// downloadEdition downloads a GeoLite2 database to dir/<edition>.mmdb. It
// writes to a temporary file first, so the old file stays until the new one
// is complete.
func downloadEdition(ctx context.Context, creds maxmindCreds, dir, edition string) error {
	req, err := creds.newRequest(ctx, edition)
	if err != nil {
		return err
	}
	resp, err := downloadClient.Do(req)
	if err != nil {
		return redact(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected status %s", resp.Status)
	}

	gz, err := gzip.NewReader(resp.Body)
	if err != nil {
		return fmt.Errorf("reading gzip: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		header, err := tr.Next()
		if err == io.EOF {
			return errors.New("no .mmdb file in the download")
		}
		if err != nil {
			return fmt.Errorf("reading tar: %w", redact(err))
		}
		if header.Typeflag != tar.TypeReg || !strings.HasSuffix(header.Name, ".mmdb") {
			continue
		}
		if header.Size > maxFileSize {
			return fmt.Errorf("%s is %d bytes, more than the limit of %d", header.Name, header.Size, maxFileSize)
		}
		return writeAtomic(filepath.Join(dir, edition+".mmdb"), io.LimitReader(tr, maxFileSize))
	}
}

func writeAtomic(dest string, r io.Reader) error {
	tmp, err := os.CreateTemp(filepath.Dir(dest), filepath.Base(dest)+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after a successful rename

	if _, err := io.Copy(tmp, r); err != nil {
		tmp.Close()
		return fmt.Errorf("writing %s: %w", dest, redact(err))
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dest)
}

// redact removes the URL from network errors, as the old download address
// has the license key in it
func redact(err error) error {
	if urlErr, ok := errors.AsType[*url.Error](err); ok {
		return fmt.Errorf("%s request failed: %w", urlErr.Op, urlErr.Err)
	}
	return err
}
