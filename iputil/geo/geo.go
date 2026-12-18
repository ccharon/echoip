// Package geo reads MaxMind GeoLite2 databases that may be replaced while the
// server runs.
package geo

import (
	"cmp"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/oschwald/maxminddb-golang/v2"
)

// City is what the city database knows about an address. Empty fields are
// unknown.
type City struct {
	Name        string
	Latitude    *float64
	Longitude   *float64
	PostalCode  string
	Timezone    string
	RegionName  string
	RegionCode  string
	CountryName string
	CountryISO  string
	CountryIsEU *bool
}

// ASN names the autonomous system that announces an address.
type ASN struct {
	AutonomousSystemNumber       uint
	AutonomousSystemOrganization string
}

// The database types that carry city and ASN records, copied from getDBType
// in geoip2-golang v2.5.0, which accepts them for its City and ASN lookups.
// A type MaxMind adds later has to be added here. The country databases hold the
// country part of the city record.
var (
	cityTypes = []string{
		"DBIP-City-Lite",
		"DBIP-Country-Lite",
		"DBIP-Country",
		"DBIP-Location (compat=City)",
		"DBIP-ISP (compat=Enterprise)",
		"DBIP-Location-ISP (compat=Enterprise)",
		"GeoLite2-City",
		"GeoLite2-Country",
		"GeoIP-City-Redacted-US",
		"GeoIP-Enterprise-Redacted-US",
		"GeoIP2-City",
		"GeoIP2-City-Africa",
		"GeoIP2-City-Asia-Pacific",
		"GeoIP2-City-Europe",
		"GeoIP2-City-North-America",
		"GeoIP2-City-South-America",
		"GeoIP2-Country",
		"GeoIP2-Enterprise",
		"GeoIP2-Precision-City",
	}
	asnTypes = []string{
		"DBIP-ASN-Lite (compat=GeoLite2-ASN)",
		"GeoLite2-ASN",
		"GeoIP2-ISP",
		"GeoIP2-Precision-ISP",
	}
)

// The records decode only the fields the service answers with. The decoder
// skips the rest of the data, such as the names in other languages. The
// maxsize limits are those of geoip2-golang v2.5.0: a longer value fails the
// lookup, so a broken or crafted database cannot fill the responses.
type names struct {
	English string `maxminddb:"en,maxsize:1024"`
}

type countryRecord struct {
	Names             names  `maxminddb:"names"`
	ISOCode           string `maxminddb:"iso_code,maxsize:16"`
	IsInEuropeanUnion bool   `maxminddb:"is_in_european_union"`
}

type cityRecord struct {
	City struct {
		Names names `maxminddb:"names"`
	} `maxminddb:"city"`
	Country           countryRecord `maxminddb:"country"`
	RegisteredCountry countryRecord `maxminddb:"registered_country"`
	Subdivisions      []struct {
		Names   names  `maxminddb:"names"`
		ISOCode string `maxminddb:"iso_code,maxsize:16"`
	} `maxminddb:"subdivisions,maxsize:32"`
	Location struct {
		Latitude  *float64 `maxminddb:"latitude"`
		Longitude *float64 `maxminddb:"longitude"`
		TimeZone  string   `maxminddb:"time_zone,maxsize:256"`
	} `maxminddb:"location"`
	Postal struct {
		Code string `maxminddb:"code,maxsize:128"`
	} `maxminddb:"postal"`
}

type asnRecord struct {
	AutonomousSystemNumber       uint   `maxminddb:"autonomous_system_number"`
	AutonomousSystemOrganization string `maxminddb:"autonomous_system_organization,maxsize:4096"`
}

// Database reads GeoIP records from files that may be replaced while the
// server runs. Every lookup holds mu for its whole duration, so Reload cannot
// close a database that is still in use.
type Database struct {
	cityPath string
	asnPath  string

	mu   sync.RWMutex
	city *maxminddb.Reader
	asn  *maxminddb.Reader
}

// Open returns a Database reading from the given files. An empty path leaves
// that database out. A file that cannot be opened is reported as an error, and
// the returned Database serves the lookups of the databases that did open.
func Open(cityDB string, asnDB string) (*Database, error) {
	d := &Database{cityPath: cityDB, asnPath: asnDB}
	return d, d.Reload()
}

// Reload opens the database files again and replaces the handles that could be
// opened. A database that fails to open keeps the handle it had, so a half
// written or corrupt file does not take working lookups down.
func (d *Database) Reload() error {
	city, cityErr := openReader(d.cityPath, cityTypes)
	asn, asnErr := openReader(d.asnPath, asnTypes)

	d.mu.Lock()
	oldCity, oldASN := d.city, d.asn
	if cityErr == nil {
		d.city = city
	}
	if asnErr == nil {
		d.asn = asn
	}
	d.mu.Unlock()

	if cityErr == nil {
		closeReader(oldCity)
	} else {
		closeReader(city)
	}
	if asnErr == nil {
		closeReader(oldASN)
	} else {
		closeReader(asn)
	}

	return errors.Join(cityErr, asnErr)
}

// openReader returns no reader for an empty path, which leaves that database
// out. A database of a type that does not carry the records looked up in it is
// refused, so a file given for the wrong flag is reported when it is opened.
func openReader(path string, types []string) (*maxminddb.Reader, error) {
	if path == "" {
		return nil, nil
	}
	r, err := maxminddb.Open(path)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(types, r.Metadata.DatabaseType) {
		_ = r.Close()
		return nil, fmt.Errorf("%s: unsupported database type %q", path, r.Metadata.DatabaseType)
	}
	return r, nil
}

func closeReader(r *maxminddb.Reader) {
	if r != nil {
		_ = r.Close()
	}
}

// City looks up addr in the city database. Without one, or for an address it
// does not hold, the result is empty and the error nil.
func (d *Database) City(addr netip.Addr) (City, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	var city City

	if d.city == nil || !addr.IsValid() {
		return city, nil
	}

	// Unmap so an IPv4-in-IPv6 address finds its IPv4 records.
	var record cityRecord
	if err := d.city.Lookup(addr.Unmap()).Decode(&record); err != nil {
		return city, err
	}

	// The city database carries country records too. The registered country
	// stands in when the country itself is unknown.
	city.CountryName = cmp.Or(record.Country.Names.English, record.RegisteredCountry.Names.English)
	city.CountryISO = cmp.Or(record.Country.ISOCode, record.RegisteredCountry.ISOCode)

	// Only the country decides EU membership, because the registered country
	// says where the block is registered rather than where it is used. It is
	// left out entirely when no country was found.
	if city.CountryName != "" || city.CountryISO != "" {
		isEU := record.Country.IsInEuropeanUnion
		city.CountryIsEU = &isEU
	}

	city.Name = record.City.Names.English

	if len(record.Subdivisions) > 0 {
		city.RegionName = record.Subdivisions[0].Names.English
		city.RegionCode = record.Subdivisions[0].ISOCode
	}

	city.Latitude = record.Location.Latitude
	city.Longitude = record.Location.Longitude

	city.PostalCode = record.Postal.Code
	city.Timezone = record.Location.TimeZone

	return city, nil
}

// ASN looks up addr in the ASN database, with the same empty results as City.
func (d *Database) ASN(addr netip.Addr) (ASN, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	if d.asn == nil || !addr.IsValid() {
		return ASN{}, nil
	}

	var record asnRecord
	if err := d.asn.Lookup(addr.Unmap()).Decode(&record); err != nil {
		return ASN{}, err
	}

	return ASN{
		AutonomousSystemNumber:       record.AutonomousSystemNumber,
		AutonomousSystemOrganization: record.AutonomousSystemOrganization,
	}, nil
}

// CityLoaded reports whether the city database file is open.
func (d *Database) CityLoaded() bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.city != nil
}

// ASNLoaded reports whether the ASN database file is open.
func (d *Database) ASNLoaded() bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.asn != nil
}

// CityBuilt returns when MaxMind built the city database, the zero time while
// none is loaded.
func (d *Database) CityBuilt() time.Time {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return buildTime(d.city)
}

// ASNBuilt returns when MaxMind built the ASN database, the zero time while
// none is loaded.
func (d *Database) ASNBuilt() time.Time {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return buildTime(d.asn)
}

func buildTime(r *maxminddb.Reader) time.Time {
	if r == nil {
		return time.Time{}
	}
	return r.Metadata.BuildTime()
}
