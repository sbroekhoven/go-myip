package main

import (
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/maxmind/mmdbwriter"
	"github.com/maxmind/mmdbwriter/mmdbtype"
)

// writeTestDB writes a small GeoLite2 style database for 81.2.69.0/24 (city
// and country) and 1.128.0.0/16 (ASN only) to dir
func writeTestDB(t *testing.T, dir, edition string) {
	t.Helper()
	w, err := mmdbwriter.New(mmdbwriter.Options{DatabaseType: edition, RecordSize: 24})
	if err != nil {
		t.Fatal(err)
	}
	insert := func(cidr string, rec mmdbtype.Map) {
		_, network, err := net.ParseCIDR(cidr)
		if err != nil {
			t.Fatal(err)
		}
		if err := w.Insert(network, rec); err != nil {
			t.Fatal(err)
		}
	}
	names := func(en string) mmdbtype.Map { return mmdbtype.Map{"en": mmdbtype.String(en)} }

	if edition == cityEdition {
		insert("81.2.69.0/24", mmdbtype.Map{
			"city":      mmdbtype.Map{"names": names("London")},
			"country":   mmdbtype.Map{"iso_code": mmdbtype.String("GB"), "names": names("United Kingdom")},
			"continent": mmdbtype.Map{"code": mmdbtype.String("EU"), "names": names("Europe")},
		})
	} else {
		insert("81.2.69.0/24", mmdbtype.Map{
			"autonomous_system_number":       mmdbtype.Uint32(20712),
			"autonomous_system_organization": mmdbtype.String("Andrews & Arnold Ltd"),
		})
		insert("1.128.0.0/16", mmdbtype.Map{
			"autonomous_system_number":       mmdbtype.Uint32(1221),
			"autonomous_system_organization": mmdbtype.String("Telstra Pty Ltd"),
		})
	}

	f, err := os.Create(filepath.Join(dir, edition+".mmdb"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := w.WriteTo(f); err != nil {
		t.Fatal(err)
	}
}

func newTestGeoDB(t *testing.T) *geoDB {
	t.Helper()
	dir := t.TempDir()
	writeTestDB(t, dir, cityEdition)
	writeTestDB(t, dir, asnEdition)
	g := &geoDB{dir: dir}
	if err := g.load(); err != nil {
		t.Fatal(err)
	}
	return g
}

func TestGeoLookup(t *testing.T) {
	g := newTestGeoDB(t)

	info, err := g.lookup(netip.MustParseAddr("81.2.69.160"))
	if err != nil {
		t.Fatal(err)
	}
	want := geoInfo{"London", "United Kingdom", "GB", "Europe", "EU", 20712, "Andrews & Arnold Ltd"}
	if info != want {
		t.Errorf("got %+v, want %+v", info, want)
	}

	// Only ASN data
	info, err = g.lookup(netip.MustParseAddr("1.128.0.1"))
	if err != nil || info.ASN != 1221 || info.Country != "" {
		t.Errorf("ASN only: got %+v, %v", info, err)
	}

	// IPv4-mapped IPv6 is looked up as IPv4
	if _, err := g.lookup(netip.MustParseAddr("::ffff:81.2.69.160")); err != nil {
		t.Errorf("mapped address: %v", err)
	}

	if _, err := g.lookup(netip.MustParseAddr("9.9.9.9")); err == nil {
		t.Error("expected no data for an unknown address")
	}
}

func TestGeoNoDatabase(t *testing.T) {
	g := &geoDB{dir: t.TempDir()}
	if err := g.load(); err == nil {
		t.Error("expected an error for missing files")
	}
	if _, err := g.lookup(netip.MustParseAddr("81.2.69.160")); err != errNoGeoData {
		t.Errorf("got %v, want errNoGeoData", err)
	}
}

func TestGeoReloadKeepsOldCopy(t *testing.T) {
	g := newTestGeoDB(t)

	// A broken new file must not replace the working database
	if err := os.WriteFile(filepath.Join(g.dir, cityEdition+".mmdb"), []byte("broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := g.load(); err == nil {
		t.Error("expected an error for the broken file")
	}
	info, err := g.lookup(netip.MustParseAddr("81.2.69.160"))
	if err != nil || info.City != "London" {
		t.Errorf("old database was not kept: %+v, %v", info, err)
	}
}

func TestMaxmindRequest(t *testing.T) {
	req, err := maxmindCreds{accountID: "123", licenseKey: "secret"}.newRequest(t.Context(), cityEdition)
	if err != nil {
		t.Fatal(err)
	}
	if user, pass, ok := req.BasicAuth(); !ok || user != "123" || pass != "secret" {
		t.Error("basic auth not set")
	}
	if got := req.URL.String(); got != "https://download.maxmind.com/geoip/databases/GeoLite2-City/download?suffix=tar.gz" || req.URL.Query().Has("license_key") {
		t.Errorf("unexpected URL %s", got)
	}
}

func TestRedactHidesKey(t *testing.T) {
	req, _ := maxmindCreds{licenseKey: "secret-key"}.newRequest(t.Context(), cityEdition)
	req.URL.Host = "127.0.0.1:1" // nothing listens here
	_, err := downloadClient.Do(req)
	if err == nil {
		t.Skip("unexpectedly connected")
	}
	if got := redact(err).Error(); strings.Contains(got, "secret-key") {
		t.Errorf("license key in error: %s", got)
	}
	if !strings.Contains(err.Error(), "secret-key") {
		t.Skip("the unredacted error has no key either, nothing to test")
	}
}
