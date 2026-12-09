package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/oschwald/geoip2-golang"
)

const (
	cityEdition = "GeoLite2-City"
	asnEdition  = "GeoLite2-ASN"
)

var errNoGeoData = errors.New("no GeoIP database loaded")

// geoInfo is the location and network of an address
type geoInfo struct {
	City          string
	Country       string
	CountryCode   string
	Continent     string
	ContinentCode string
	ASN           uint
	Organization  string
}

// geoDB holds the GeoLite2 databases in memory. They are opened once and
// swapped as a whole when new ones are downloaded, so lookups never wait for
// a file and never see a half-written database.
type geoDB struct {
	dir     string
	readers atomic.Pointer[geoReaders]
}

type geoReaders struct {
	city *geoip2.Reader
	asn  *geoip2.Reader
}

// lookup returns what the databases know about addr
func (g *geoDB) lookup(addr netip.Addr) (geoInfo, error) {
	var info geoInfo
	rs := g.readers.Load()
	if rs == nil || (rs.city == nil && rs.asn == nil) {
		return info, errNoGeoData
	}
	ip := net.IP(addr.Unmap().AsSlice())

	found := false
	if rs.city != nil {
		if rec, err := rs.city.City(ip); err == nil && (rec.Country.IsoCode != "" || rec.Continent.Code != "") {
			info.City = rec.City.Names["en"]
			info.Country = rec.Country.Names["en"]
			info.CountryCode = rec.Country.IsoCode
			info.Continent = rec.Continent.Names["en"]
			info.ContinentCode = rec.Continent.Code
			found = true
		}
	}
	if rs.asn != nil {
		if rec, err := rs.asn.ASN(ip); err == nil && rec.AutonomousSystemNumber != 0 {
			info.ASN = rec.AutonomousSystemNumber
			info.Organization = rec.AutonomousSystemOrganization
			found = true
		}
	}
	if !found {
		return info, fmt.Errorf("no data for %s", addr)
	}
	return info, nil
}

// load reads the databases from disk. A database that can't be read keeps
// the copy that is already loaded.
func (g *geoDB) load() error {
	old := g.readers.Load()
	next := &geoReaders{}
	if old != nil {
		*next = *old
	}

	var errs []error
	for _, edition := range []string{cityEdition, asnEdition} {
		data, err := os.ReadFile(filepath.Join(g.dir, edition+".mmdb"))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		// FromBytes keeps the database in memory. Unlike Open it doesn't
		// map the file, so replacing or deleting the file is always safe.
		r, err := geoip2.FromBytes(data)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", edition, err))
			continue
		}
		if edition == cityEdition {
			next.city = r
		} else {
			next.asn = r
		}
	}
	g.readers.Store(next)
	return errors.Join(errs...)
}

// keepUpdated loads the databases from an earlier run, downloads fresh ones
// and then refreshes them every interval until ctx is cancelled
func (g *geoDB) keepUpdated(ctx context.Context, creds maxmindCreds, interval time.Duration) {
	if err := g.load(); err == nil {
		slog.Info("loaded GeoIP databases from disk", "dir", g.dir)
	}
	g.refresh(ctx, creds)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			g.refresh(ctx, creds)
		}
	}
}

func (g *geoDB) refresh(ctx context.Context, creds maxmindCreds) {
	if err := os.MkdirAll(g.dir, 0o755); err != nil {
		slog.Error("creating GeoIP directory", "error", err)
		return
	}
	for _, edition := range []string{cityEdition, asnEdition} {
		if err := downloadEdition(ctx, creds, g.dir, edition); err != nil {
			slog.Error("downloading GeoIP database, keeping the previous copy", "edition", edition, "error", err)
			continue
		}
		slog.Info("downloaded GeoIP database", "edition", edition)
	}
	if err := g.load(); err != nil {
		slog.Warn("loading GeoIP databases", "error", err)
	}
}
