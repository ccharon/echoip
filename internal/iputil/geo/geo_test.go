package geo

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// The MaxMind test databases, small files with made-up records. See
// testdata/README.md.
const (
	testCity = "testdata/GeoLite2-City-Test.mmdb"
	testASN  = "testdata/GeoLite2-ASN-Test.mmdb"
)

// databases returns the paths of the GeoLite2 files if they have been
// downloaded, and the test databases otherwise, so the tests run in CI as
// well.
func databases(t *testing.T) (string, string) {
	t.Helper()

	dir := filepath.Join("..", "..", "..", "data")
	city := filepath.Join(dir, "GeoLite2-City.mmdb")
	asn := filepath.Join(dir, "GeoLite2-ASN.mmdb")

	for _, path := range []string{city, asn} {
		if _, err := os.Stat(path); err != nil {
			return testCity, testASN
		}
	}
	return city, asn
}

func TestReloadDuringLookups(t *testing.T) {
	city, asn := databases(t)

	d, err := Open(city, asn)
	if err != nil {
		t.Fatal(err)
	}

	addr := netip.MustParseAddr("89.160.20.112")
	done := make(chan struct{})

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
					if _, err := d.City(addr); err != nil {
						t.Error(err)
						return
					}
					if _, err := d.ASN(addr); err != nil {
						t.Error(err)
						return
					}
					d.CityLoaded()
					d.ASNLoaded()
				}
			}
		})
	}

	for range 20 {
		if err := d.Reload(); err != nil {
			t.Fatal(err)
		}
	}

	close(done)
	wg.Wait()
}

func TestOpenMissingDatabase(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "absent.mmdb"), "")
	if err == nil {
		t.Fatal("expected error")
	}
	if d.CityLoaded() || d.ASNLoaded() {
		t.Error("expected no database to be in use")
	}
	if _, err := d.City(netip.MustParseAddr("8.8.8.8")); err != nil {
		t.Errorf("expected lookups on an empty database to succeed: %v", err)
	}
	if _, err := d.ASN(netip.MustParseAddr("8.8.8.8")); err != nil {
		t.Errorf("expected lookups on an empty database to succeed: %v", err)
	}
}

func TestReloadAfterMissingDatabase(t *testing.T) {
	city, asn := databases(t)

	d, err := Open(filepath.Join(t.TempDir(), "absent.mmdb"), asn)
	if err == nil {
		t.Fatal("expected error")
	}

	// The database that did open is in use, although the other one failed.
	if d.CityLoaded() {
		t.Error("expected no city database")
	}
	if !d.ASNLoaded() {
		t.Error("expected the ASN database to be in use")
	}

	d.cityPath = city
	if err := d.Reload(); err != nil {
		t.Fatal(err)
	}
	if !d.CityLoaded() || !d.ASNLoaded() {
		t.Fatal("expected both databases to be in use")
	}

	record, err := d.City(netip.MustParseAddr("89.160.20.112"))
	if err != nil {
		t.Fatal(err)
	}
	if record.CountryISO == "" {
		t.Error("expected a country after the database loaded")
	}

	asnRecord, err := d.ASN(netip.MustParseAddr("89.160.20.112"))
	if err != nil {
		t.Fatal(err)
	}
	if asnRecord.AutonomousSystemNumber == 0 || asnRecord.AutonomousSystemOrganization == "" {
		t.Errorf("expected an AS number and organization, got %+v", asnRecord)
	}
}

func TestReloadKeepsDatabasesOnError(t *testing.T) {
	city, asn := databases(t)

	d, err := Open(city, asn)
	if err != nil {
		t.Fatal(err)
	}

	d.cityPath = filepath.Join(t.TempDir(), "absent.mmdb")
	if err := d.Reload(); err == nil {
		t.Fatal("expected error")
	}

	// The previous databases are still usable.
	record, err := d.City(netip.MustParseAddr("89.160.20.112"))
	if err != nil {
		t.Fatal(err)
	}
	if record.CountryISO == "" {
		t.Error("expected a country after a failed reload")
	}
}

// An address the database does not know must leave every field empty, so the
// JSON response carries none of them.
func TestCityWithoutData(t *testing.T) {
	cityFile, asnFile := databases(t)

	d, err := Open(cityFile, asnFile)
	if err != nil {
		t.Fatal(err)
	}
	city, err := d.City(netip.MustParseAddr("10.0.0.5"))
	if err != nil {
		t.Fatal(err)
	}
	if city.CountryIsEU != nil {
		t.Errorf("CountryIsEU = %t, want nil", *city.CountryIsEU)
	}
	if city != (City{}) {
		t.Errorf("expected the zero value, got %+v", city)
	}
}

// A country that is not in the EU still reports the field, because false is an
// answer there.
func TestCityOutsideEU(t *testing.T) {
	cityFile, asnFile := databases(t)

	d, err := Open(cityFile, asnFile)
	if err != nil {
		t.Fatal(err)
	}
	city, err := d.City(netip.MustParseAddr("81.2.69.142"))
	if err != nil {
		t.Fatal(err)
	}
	if city.CountryIsEU == nil {
		t.Fatal("expected CountryIsEU to be set")
	}
	if *city.CountryIsEU {
		t.Error("expected the United Kingdom to be outside the EU")
	}
}

func TestBuildTimes(t *testing.T) {
	city, asn := databases(t)

	d, err := Open(city, asn)
	if err != nil {
		t.Fatal(err)
	}

	if d.CityBuilt().IsZero() {
		t.Error("expected a build time for the city database")
	}
	if d.ASNBuilt().IsZero() {
		t.Error("expected a build time for the ASN database")
	}

	empty, err := Open("", "")
	if err != nil {
		t.Fatal(err)
	}
	if !empty.CityBuilt().IsZero() || !empty.ASNBuilt().IsZero() {
		t.Error("expected no build time without a database")
	}
}

// The records decode into the fields the service answers with. The values are
// those of the test databases.
func TestLookup(t *testing.T) {
	d, err := Open(testCity, testASN)
	if err != nil {
		t.Fatal(err)
	}

	london := City{Name: "London", Latitude: new(51.5142), Longitude: new(-0.0931), Timezone: "Europe/London",
		RegionName: "England", RegionCode: "ENG", CountryName: "United Kingdom", CountryISO: "GB", CountryIsEU: new(false)}
	tests := []struct {
		addr string
		city City
		asn  ASN
	}{
		{"81.2.69.142", london, ASN{}},
		// A mapped address finds the IPv4 record.
		{"::ffff:81.2.69.142", london, ASN{}},
		// The country is outside the EU and the registered country, France,
		// is inside: only the country counts.
		{"2.125.160.217", City{Name: "Boxford", Latitude: new(51.75), Longitude: new(-1.25), PostalCode: "OX1",
			Timezone: "Europe/London", RegionName: "England", RegionCode: "ENG", CountryName: "United Kingdom",
			CountryISO: "GB", CountryIsEU: new(false)}, ASN{}},
		{"89.160.20.112", City{Name: "Linköping", Latitude: new(58.4167), Longitude: new(15.6167),
			Timezone: "Europe/Stockholm", RegionName: "Östergötland County", RegionCode: "E", CountryName: "Sweden",
			CountryISO: "SE", CountryIsEU: new(true)}, ASN{29518, "Bredband2 AB"}},
		{"2001:218::1", City{Latitude: new(35.68536), Longitude: new(139.75309), Timezone: "Asia/Tokyo",
			CountryName: "Japan", CountryISO: "JP", CountryIsEU: new(false)}, ASN{}},
		// A location without a country leaves the EU flag out.
		{"2a02:d500::1", City{Latitude: new(48.69096), Longitude: new(9.14062), Timezone: "Europe/Vaduz"}, ASN{}},
		// Only the ASN database knows the address.
		{"1.128.0.0", City{}, ASN{1221, "Telstra Pty Ltd"}},
	}
	for _, tt := range tests {
		addr := netip.MustParseAddr(tt.addr)
		city, err := d.City(addr)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := flatten(city), flatten(tt.city); got != want {
			t.Errorf("%s: City = %+v, want %+v", tt.addr, got, want)
		}
		asn, err := d.ASN(addr)
		if err != nil {
			t.Fatal(err)
		}
		if asn != tt.asn {
			t.Errorf("%s: ASN = %+v, want %+v", tt.addr, asn, tt.asn)
		}
	}
}

// flatCity is a City with its pointers read, so two can be compared and
// printed. A missing value reads as "-".
type flatCity struct {
	City                           City
	Latitude, Longitude, CountryEU string
}

func flatten(c City) flatCity {
	show := func(v any) string {
		switch p := v.(type) {
		case *float64:
			if p != nil {
				return fmt.Sprint(*p)
			}
		case *bool:
			if p != nil {
				return fmt.Sprint(*p)
			}
		}
		return "-"
	}
	f := flatCity{Latitude: show(c.Latitude), Longitude: show(c.Longitude), CountryEU: show(c.CountryIsEU)}
	c.Latitude, c.Longitude, c.CountryIsEU = nil, nil, nil
	f.City = c
	return f
}

// A file given for the wrong flag is refused when it is opened, and a reload
// with one keeps the database that was in use.
func TestWrongDatabaseType(t *testing.T) {
	for _, tt := range []struct{ city, asn, want string }{
		{testASN, "", `unsupported database type "GeoLite2-ASN"`},
		{"", testCity, `unsupported database type "GeoLite2-City"`},
	} {
		d, err := Open(tt.city, tt.asn)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("Open(%q, %q) = %v, want %q", tt.city, tt.asn, err, tt.want)
		}
		if d.CityLoaded() || d.ASNLoaded() {
			t.Errorf("Open(%q, %q): expected no database in use", tt.city, tt.asn)
		}
	}

	d, err := Open(testCity, "")
	if err != nil {
		t.Fatal(err)
	}
	d.cityPath = testASN
	if err := d.Reload(); err == nil {
		t.Fatal("expected the reload to fail")
	}
	if !d.CityLoaded() {
		t.Fatal("expected the city database to stay in use")
	}
	city, err := d.City(netip.MustParseAddr("81.2.69.142"))
	if err != nil {
		t.Fatal(err)
	}
	if city.Name != "London" {
		t.Errorf("expected lookups from the old file, got %+v", city)
	}
}
