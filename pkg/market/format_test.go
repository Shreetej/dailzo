package market

import (
	"testing"
	"time"
)

func TestSaudiFormats(t *testing.T) {
	cases := []struct {
		format, in, want string
		ok               bool
	}{
		{"sa_mobile", "55 123 4567", "+966551234567", true},
		{"sa_mobile", "+966 55 123 4567", "+966551234567", true},
		{"sa_mobile", "0551234567", "+966551234567", true},
		{"sa_mobile", "١١٢٣٤٥٦٧٨٩", "", false},
		{"sa_mobile", "11 234 5678", "", false},
		{"sa_phone", "11 234 5678", "+966112345678", true},
		{"sa_phone", "055 123 4567", "+966551234567", true},
		{"sa_phone", "19 234 5678", "", false},
		{"sa_id", "1012345672", "1012345672", true},
		{"sa_id", "1012345671", "", false},
		{"sa_id", "3012345672", "", false},
		{"sa_id", "101234567", "", false},
		{"sa_licence", "2234567890", "2234567890", true},
		{"sa_licence", "12345", "", false},
		{"sa_cr", "1010 987 654", "1010987654", true},
		{"sa_cr", "101098765", "", false},
		{"sa_vat", "300123456700003", "300123456700003", true},
		{"sa_vat", "300123456700004", "", false},
		{"sa_vat", "30012345670003", "", false},
		{"sa_iban", "SA03 8000 0000 6080 1016 7519", "SA0380000000608010167519", true},
		{"sa_iban", "sa0380000000608010167519", "SA0380000000608010167519", true},
		{"sa_iban", "SA0480000000608010167519", "", false},
		{"sa_iban", "GB29NWBK60161331926819", "", false},
		{"sa_short_address", "rrrd 2929", "RRRD2929", true},
		{"sa_short_address", "", "", true},
		{"sa_short_address", "RRR2929", "", false},
		{"sa_building", "2929", "2929", true},
		{"sa_building", "292", "", false},
		{"sa_plate", "abc 1234", "ABC 1234", true},
		{"sa_plate", "أ ب ج ١٢٣٤", "أ ب ج 1234", true},
		{"sa_plate", "1234", "", false},
		{"sa_plate", "ABCD 1", "", false},
		{"licence", "41029384756", "41029384756", true},
		{"licence", "!!", "", false},
		{"name", "Faisal Al-Harbi", "Faisal Al-Harbi", true},
		{"name", "فيصل الحربي", "فيصل الحربي", true},
		{"name", "Faisal", "", false},
	}
	for _, c := range cases {
		got, p := Check(c.format, c.in)
		if (p == nil) != c.ok || (c.ok && got != c.want) {
			t.Errorf("%s(%q) = %q, problem %v; want %q ok=%v", c.format, c.in, got, p, c.want, c.ok)
		}
		if p != nil && (p.En == "" || p.Ar == "") {
			t.Errorf("%s(%q): problem must be in English and Arabic", c.format, c.in)
		}
	}
}

func TestExpiry(t *testing.T) {
	today := time.Date(2026, 12, 6, 15, 0, 0, 0, time.UTC)
	if _, p := Expiry("2026-12-07", today); p != nil {
		t.Errorf("tomorrow refused: %v", p)
	}
	if _, p := Expiry("2026-12-06", today); p == nil {
		t.Error("today accepted")
	}
	if _, p := Expiry("7 Dec", today); p == nil {
		t.Error("bad date accepted")
	}
}

func TestEveryRoleHasDocsInEveryCountry(t *testing.T) {
	for code, c := range countries {
		for role := range Roles {
			if len(c.DocsFor(role)) == 0 {
				t.Errorf("%s: no documents for %s", code, role)
			}
			for _, d := range c.DocsFor(role) {
				if d.Title.Ar == "" || d.File.Ar == "" {
					t.Errorf("%s/%s/%s: missing Arabic", code, role, d.Code)
				}
				if d.Number != nil {
					if _, ok := formats[d.Number.Format]; !ok {
						t.Errorf("%s/%s: unknown format %q", code, d.Code, d.Number.Format)
					}
				}
			}
		}
		for _, f := range append([]Field{c.Mobile, c.OrderPhone, c.ID, c.Plate, c.IBAN}, c.Address...) {
			if _, ok := formats[f.Format]; !ok {
				t.Errorf("%s: field %s has unknown format %q", code, f.Key, f.Format)
			}
		}
	}
}

// The joining map starts at the city's centre when the phone's location is
// off, so every city needs one.
func TestEveryCityHasACentre(t *testing.T) {
	for code, c := range countries {
		if len(c.Cities) == 0 {
			t.Errorf("%s: no cities", code)
		}
		for _, city := range c.Cities {
			if city.Lat == 0 || city.Lng == 0 || city.Lat < -90 || city.Lat > 90 || city.Lng < -180 || city.Lng > 180 || city.Name.Ar == "" {
				t.Errorf("%s/%s: centre %v,%v", code, city.Code, city.Lat, city.Lng)
			}
		}
		if s := c.Spec("delivery_partner", "en"); s.Cities[0].Lat != c.Cities[0].Lat {
			t.Errorf("%s: spec drops the city centre", code)
		}
	}
}
